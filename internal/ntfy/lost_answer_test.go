package ntfy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// attempt is what happens to one message on its way to the topic and back.
type attempt struct {
	// refused means that the message does not get into the topic.
	refused bool
	// answer replaces ntfy's answer.
	answer http.HandlerFunc
}

// topic is an ntfy server that, unlike server, remembers its messages. As in ntfy, a second
// message with the same sequence ID does not replace the first one (TestServer_UpdateMessage in
// https://github.com/binwiederhier/ntfy/blob/v2.40.0/server/server_test.go).
type topic struct {
	// attempts and searches fail in this order; the ones after that succeed.
	attempts []attempt
	searches []http.HandlerFunc

	mu           sync.Mutex
	sent, stored []string // sequence IDs
	searched     int
}

func (s *topic) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	s.handle(request)(w, request)
}

// handle changes the topic and returns the answer.
func (s *topic) handle(request *http.Request) http.HandlerFunc {
	s.mu.Lock()
	defer s.mu.Unlock()
	if request.Method == http.MethodGet {
		s.searched++
		if s.searched <= len(s.searches) {
			return s.searches[s.searched-1]
		}
		return messages(slices.Clone(s.stored)...)
	}
	var published struct {
		SequenceID string `json:"sequence_id"`
	}
	if err := json.NewDecoder(request.Body).Decode(&published); err != nil {
		return status(http.StatusBadRequest, 0)
	}
	s.sent = append(s.sent, published.SequenceID)
	next := attempt{answer: messages(published.SequenceID)}
	if len(s.sent) <= len(s.attempts) {
		next = s.attempts[len(s.sent)-1]
	}
	if !next.refused {
		s.stored = append(s.stored, published.SequenceID)
	}
	return next.answer
}

func messages(ids ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for _, id := range ids {
			_, _ = fmt.Fprintf(w, `{"id":"example","event":"message","sequence_id":%q}`+"\n", id)
		}
	}
}

func status(code, retryAfter int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		}
		w.WriteHeader(code)
	}
}

// halfway answers a search with an older message and the error that ntfy sends in place of the rest.
func halfway(w http.ResponseWriter, request *http.Request) {
	messages("oci-older")(w, request)
	_, _ = io.WriteString(w, `{"code":42905,"http":429,"error":"limit reached"}`+"\n")
}

func page(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>\n</html>\n") }

func disconnect(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func startOfAnswer(w http.ResponseWriter) {
	_, _ = io.WriteString(w, `{"id":"example","ev`)
	_ = http.NewResponseController(w).Flush()
}

func half(w http.ResponseWriter, request *http.Request) {
	startOfAnswer(w)
	disconnect(w, request)
}

func stuck(w http.ResponseWriter, request *http.Request) {
	startOfAnswer(w)
	<-request.Context().Done()
}

func silent(_ http.ResponseWriter, request *http.Request) { <-request.Context().Done() }

func TestPublishLooksForAMessageWhoseAnswerWasLost(t *testing.T) {
	const invocation = 28 * time.Second
	for name, test := range map[string]struct {
		attempts               []attempt
		searches               []http.HandlerFunc
		deadline               time.Duration
		sent, stored, searched int
		fails                  bool
	}{
		"no answer":                {attempts: []attempt{{answer: disconnect}}, deadline: invocation, sent: 1, stored: 1, searched: 1},
		"half an answer":           {attempts: []attempt{{answer: half}}, deadline: invocation, sent: 1, stored: 1, searched: 1},
		"an answer that stops":     {attempts: []attempt{{answer: stuck}}, deadline: invocation, sent: 1, stored: 1, searched: 1},
		"a proxy's error":          {attempts: []attempt{{answer: status(502, 0)}}, deadline: invocation, sent: 1, stored: 1, searched: 1},
		"a message that got lost":  {attempts: []attempt{{refused: true, answer: status(502, 0)}}, deadline: invocation, sent: 2, stored: 1, searched: 1},
		"a refused message":        {attempts: []attempt{{refused: true, answer: status(429, 0)}}, deadline: invocation, sent: 2, stored: 1},
		"a search that is refused": {attempts: []attempt{{answer: disconnect}}, searches: []http.HandlerFunc{status(403, 0)}, deadline: invocation, sent: 2, stored: 2, searched: 1},
		// The first attempt takes 15 seconds and the pause up to 2, so a search of 5 seconds
		// would leave less than lastAttempt.
		"a search that is silent": {attempts: []attempt{{answer: stuck}}, searches: []http.HandlerFunc{silent}, deadline: 22500 * time.Millisecond, sent: 2, stored: 2, searched: 1},
		"a refusal after a failed search": {
			attempts: []attempt{{answer: disconnect}, {refused: true, answer: status(429, 0)}}, searches: []http.HandlerFunc{status(503, 0)},
			deadline: invocation, sent: 2, stored: 1, searched: 2,
		},
		"a refusal after half a search": {
			attempts: []attempt{{answer: disconnect}, {refused: true, answer: status(429, 0)}}, searches: []http.HandlerFunc{halfway},
			deadline: invocation, sent: 2, stored: 1, searched: 2,
		},
		"a refusal after a search that got a page": {
			attempts: []attempt{{answer: disconnect}, {refused: true, answer: status(429, 0)}}, searches: []http.HandlerFunc{page},
			deadline: invocation, sent: 2, stored: 1, searched: 2,
		},
		"a message that ntfy stores after the search": {
			attempts: []attempt{{answer: disconnect}, {refused: true, answer: status(429, 3600)}}, searches: []http.HandlerFunc{messages()},
			deadline: invocation, sent: 2, stored: 1, searched: 2,
		},
		"a refused token after a failed search": {
			attempts: []attempt{{answer: disconnect}, {refused: true, answer: status(401, 0)}}, searches: []http.HandlerFunc{status(503, 0)},
			deadline: invocation, sent: 2, stored: 1, searched: 2,
		},
		"a refused token after a failed search, nothing stored": {
			attempts: []attempt{{refused: true, answer: disconnect}, {refused: true, answer: status(401, 0)}}, searches: []http.HandlerFunc{status(503, 0)},
			deadline: invocation, sent: 2, searched: 2, fails: true,
		},
		"a refused token":                             {attempts: []attempt{{refused: true, answer: status(401, 0)}}, deadline: invocation, sent: 1, fails: true},
		"a pause beyond the deadline":                 {attempts: []attempt{{answer: status(503, 3600)}}, deadline: invocation, sent: 1, stored: 1, searched: 1},
		"a pause beyond the deadline, nothing stored": {attempts: []attempt{{refused: true, answer: status(503, 3600)}}, deadline: invocation, sent: 1, searched: 1, fails: true},
		"a refusal beyond the deadline":               {attempts: []attempt{{refused: true, answer: status(429, 3600)}}, deadline: invocation, sent: 1, fails: true},
		"no time for another attempt":                 {attempts: []attempt{{answer: disconnect}}, deadline: lastAttempt + firstWait/4, sent: 1, stored: 1, searched: 1},
	} {
		for _, id := range []string{"oci-1", ""} {
			t.Run(fmt.Sprintf("%s, ID %q", name, id), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ntfy := &topic{attempts: test.attempts, searches: test.searches}
					server := httptest.NewTestServer(t, ntfy)
					server.EnableHTTP2 = true
					client := &Client{Host: "ntfy.example.com", Topic: "example-topic", Token: "example-token", Transport: server.Client().Transport}

					ctx, cancel := context.WithTimeout(t.Context(), test.deadline)
					defer cancel()
					start := time.Now()
					err := client.Publish(ctx, message, id)
					took := time.Since(start)
					synctest.Wait()

					if (err != nil) != test.fails {
						t.Errorf("got %v, want an error: %t", err, test.fails)
					}
					if len(ntfy.sent) != test.sent || len(ntfy.stored) != test.stored || ntfy.searched != test.searched {
						t.Errorf("sent %d, stored %d, searched %d times; want %d, %d and %d",
							len(ntfy.sent), len(ntfy.stored), ntfy.searched, test.sent, test.stored, test.searched)
					}
					for _, sent := range ntfy.sent {
						if sent == "" || sent != ntfy.sent[0] || id != "" && sent != id {
							t.Errorf("sent the sequence IDs %q, want one", ntfy.sent)
						}
					}
					// The last attempt gets its answer at once, so it started when Publish returned.
					if left := test.deadline - took; left < lastAttempt {
						t.Errorf("the last attempt had %v left, want at least %v", left, lastAttempt)
					}
				})
			})
		}
	}
}

func TestTheLastAttemptLeavesTimeForASearch(t *testing.T) {
	for name, test := range map[string]struct {
		attempts []attempt
		deadline time.Duration
	}{
		"the second attempt": {attempts: []attempt{{refused: true, answer: stuck}, {answer: stuck}}, deadline: 28 * time.Second},
		"the only attempt":   {attempts: []attempt{{answer: stuck}}, deadline: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ntfy := &topic{attempts: test.attempts}
				server := httptest.NewTestServer(t, ntfy)
				server.EnableHTTP2 = true
				client := &Client{Host: "ntfy.example.com", Topic: "example-topic", Token: "example-token", Transport: server.Client().Transport}
				ctx, cancel := context.WithTimeout(t.Context(), test.deadline)
				defer cancel()
				err := client.Publish(ctx, message, "oci-1")
				synctest.Wait()
				if err != nil || len(ntfy.sent) != len(test.attempts) || len(ntfy.stored) != 1 {
					t.Errorf("got %v, sent %d and stored %d times", err, len(ntfy.sent), len(ntfy.stored))
				}
			})
		})
	}
}

func TestABrokenAnswerDoesNotBlameTheHost(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if (request.ProtoMajor == 2) != http2 {
				t.Errorf("HTTP/2 %t: the client used %s", http2, request.Proto)
			}
			half(w, request)
		}))
		server.EnableHTTP2 = http2
		client := &Client{Host: "ntfy.example.com", Transport: server.Client().Transport}
		if err := client.Publish(t.Context(), message, "oci-1"); err == nil || errors.Is(err, errAnswer) {
			t.Errorf("HTTP/2 %t: got %v", http2, err)
		}
	}
}
