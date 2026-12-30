package ntfy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
)

var message = event.Message{Title: "CRITICAL · 示例", Text: "a < b", Tag: "rotating_light", Priority: 5, Click: "https://example.com/?a=1&b=2"}

type call struct {
	method, url, token string
	body               map[string]any
	size               int
}

// server answers one reply per request, and the last one again after that. A status of 0
// is a connection error. After the first request, a search finds nothing and uses no reply.
type server struct {
	replies []http.Response
	calls   []call
	logs    bytes.Buffer
}

func (s *server) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodGet && len(s.calls) > 0 {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
	}
	got := call{method: request.Method, url: request.URL.String(), token: request.Header.Get("Authorization")}
	if content, err := io.ReadAll(request.Body); err != nil {
		return nil, err
	} else if got.size = len(content); got.size > 0 {
		if err := json.Unmarshal(content, &got.body); err != nil {
			return nil, err
		}
	}
	reply := s.replies[min(len(s.calls), len(s.replies)-1)]
	s.calls = append(s.calls, got)
	if reply.StatusCode == 0 {
		return nil, errors.New("connection refused")
	}
	reply.Request = request
	if reply.Body == nil {
		reply.Body = io.NopCloser(strings.NewReader(`{"id":"example","event":"message"}`))
	}
	return &reply, nil
}

// silentServer accepts requests but never answers. It counts the messages.
type silentServer struct{ messages int }

func (s *silentServer) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodPost {
		s.messages++
	}
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func statuses(codes ...int) *server {
	s := &server{}
	for _, code := range codes {
		s.replies = append(s.replies, http.Response{StatusCode: code})
	}
	return s
}

func (s *server) client() *Client {
	return &Client{
		Host: "ntfy.example.com", Topic: "example-topic", Token: "example-token", Transport: s,
		Log: slog.New(slog.NewTextHandler(&s.logs, nil)),
	}
}

func TestPublishRequest(t *testing.T) {
	s := statuses(200)
	if err := s.client().Publish(t.Context(), message, "oci-1"); err != nil {
		t.Fatal(err)
	}
	got := s.calls[0]
	if got.method != "POST" || got.url != "https://ntfy.example.com/" || got.token != "Bearer example-token" {
		t.Errorf("got %+v", got)
	}
	for field, want := range map[string]any{
		"topic": "example-topic", "title": message.Title, "message": "a < b", "priority": 5.0, "click": message.Click, "sequence_id": "oci-1",
	} {
		if got.body[field] != want {
			t.Errorf("%s: got %v, want %v", field, got.body[field], want)
		}
	}

	if err := s.client().Publish(t.Context(), event.Message{Title: strings.Repeat("中", 400)}, ""); err != nil {
		t.Fatal(err)
	}
	got = s.calls[1]
	if title := got.body["title"]; title != strings.Repeat("中", 341) {
		t.Errorf("a long title was not cut to 1024 bytes: %v", title)
	}
	for _, field := range []string{"click", "sequence_id"} {
		if _, ok := got.body[field]; ok {
			t.Errorf("an empty %s was sent", field)
		}
	}
}

func TestPublishKeepsTheJSONWithinNtfysLimit(t *testing.T) {
	for name, text := range map[string]string{
		"quotes":             strings.Repeat(`"`, 4096),
		"control characters": strings.Repeat("\x01", 4096),
		"characters":         strings.Repeat("中\x01", 1024),
	} {
		t.Run(name, func(t *testing.T) {
			s := statuses(200)
			long := event.Message{Title: strings.Repeat("中", 341), Text: text, Tag: "bell", Priority: 3, Click: "https://example.com/" + strings.Repeat("a", 500)}
			if err := s.client().Publish(t.Context(), long, "oci-1"); err != nil {
				t.Fatal(err)
			}
			got := s.calls[0]
			sent := got.body["message"].(string)
			if got.size >= 8192 || got.size < 8192-13 && sent != text {
				t.Errorf("sent %d bytes, want less than 8192 and no more cut than needed", got.size)
			}
			if sent == "" || !strings.HasPrefix(text, sent) {
				t.Errorf("the text is not the start of the original: %q", sent)
			}
		})
	}
}

func TestPublishNeedsNtfysConfirmation(t *testing.T) {
	for _, answer := range []string{"", "<html>Sign in</html>", "{}", `{"id":"example","event":"open"}`, `{"event":"message"}`} {
		s := statuses(200)
		s.replies[0].Body = io.NopCloser(strings.NewReader(answer))
		if err := s.client().Publish(t.Context(), message, "oci-1"); !errors.Is(err, errAnswer) {
			t.Errorf("%q: got %v", answer, err)
		}
	}
}

func TestPublishRetriesWithoutAConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		s := statuses(200, 200)
		s.replies[0].Body = http.NoBody
		if err := s.client().Publish(ctx, message, ""); err != nil {
			t.Fatal(err)
		}
		if len(s.calls) != 2 || s.calls[0].body["sequence_id"] != s.calls[1].body["sequence_id"] {
			t.Errorf("got %+v, want two attempts with one sequence ID", s.calls)
		}
	})
}

func TestPublishLeavesOutAnUnsuitableLink(t *testing.T) {
	for _, click := range []string{"http://example.com/", "javascript:alert(1)", "https://example.com/" + strings.Repeat("a", 8192), "https://example.com/" + strings.Repeat("\x01", 1500)} {
		s := statuses(200)
		if err := s.client().Publish(t.Context(), event.Message{Title: "example", Text: "example", Click: click}, "oci-1"); err != nil {
			t.Fatal(err)
		}
		if body := s.calls[0].body; body["click"] != nil || body["message"] != "example" {
			t.Errorf("%.30s: sent %v", click, body)
		}
	}
}

func TestTheDefaultTransportChecksItsConnections(t *testing.T) {
	transport, ok := (&Client{}).transport().(*http.Transport)
	if !ok || transport.HTTP2 == nil || transport.HTTP2.SendPingTimeout == 0 || transport.HTTP2.PingTimeout == 0 {
		t.Errorf("a client without a transport uses %#v, want one that checks silent connections", transport)
	}
}

func TestCutStopsAtTheStart(t *testing.T) {
	if got := cut("\x80\x80", 1); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestPublishRetriesUntilNtfyIsBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		s := statuses(0, 503, 429, 502, 500, 408, 200)
		start := time.Now()
		if err := s.client().Publish(ctx, message, "oci-1"); err != nil {
			t.Fatal(err)
		}
		if len(s.calls) != 7 {
			t.Errorf("got %d attempts, want 7", len(s.calls))
		}
		for _, each := range s.calls {
			if each.body["sequence_id"] != "oci-1" {
				t.Error("an attempt had another sequence ID")
			}
		}
		// The pauses are at most 2, 4, 8, 16, 32 and 60 seconds, and at least half of that.
		if waited := time.Since(start); waited < 61*time.Second || waited > 122*time.Second {
			t.Errorf("waited %v", waited)
		}
	})
}

func TestPublishRetriesWithOneIDWhenNoneIsGiven(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		s := statuses(0, 200)
		if err := s.client().Publish(ctx, message, ""); err != nil {
			t.Fatal(err)
		}
		first, second := s.calls[0].body["sequence_id"], s.calls[1].body["sequence_id"]
		if first == nil || first != second {
			t.Errorf("got sequence IDs %v and %v", first, second)
		}
		if logs := s.logs.String(); strings.Count(logs, "trying again") != 1 || strings.Contains(logs, "example-t") {
			t.Errorf("got logs %q", logs)
		}
	})
}

func TestPublishRetriesWithoutALog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		client := statuses(503, 200).client()
		client.Log = nil
		if err := client.Publish(ctx, message, "oci-1"); err != nil {
			t.Error(err)
		}
	})
}

func TestPublishDoesNotRetryAnInvalidHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
	defer cancel()
	client := statuses(200).client()
	client.Host = "ntfy example"
	if err := client.Publish(ctx, message, ""); !errors.Is(err, errRequest) {
		t.Errorf("got %v", err)
	}
}

func TestPublishGivesUpBeforeTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		s := statuses(503)
		start := time.Now()
		err := s.client().Publish(ctx, message, "oci-1")
		if status, ok := errors.AsType[*statusError](err); !ok || status.Code != 503 {
			t.Errorf("got %v", err)
		}
		if waited := time.Since(start); ctx.Err() != nil || waited < 48*time.Minute {
			t.Errorf("gave up after %v", waited)
		}
		if len(s.calls) < 50 || len(s.calls) > 110 {
			t.Errorf("got %d attempts", len(s.calls))
		}
	})
}

func TestPublishUsesAShortDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
		defer cancel()
		client := statuses(200).client()
		silent := &silentServer{}
		client.Transport = silent
		if err := client.Publish(ctx, message, "oci-1"); err == nil || silent.messages != 2 {
			t.Errorf("Publish() = %v after %d attempts, want an error after 2", err, silent.messages)
		}
	})
}

func TestStatusErrorNamesNtfysCode(t *testing.T) {
	for body, want := range map[string]string{
		`{"code":42908,"http":429,"error":"limit reached for example-topic"}`: "ntfy answered 429 Too Many Requests (code 42908)",
		"<html>example-topic</html>":                                          "ntfy answered 429 Too Many Requests",
	} {
		s := statuses(429)
		s.replies[0].Body = io.NopCloser(strings.NewReader(body))
		if err := s.client().Publish(t.Context(), message, "oci-1"); err == nil || err.Error() != want {
			t.Errorf("Publish() = %v, want %q", err, want)
		}
	}
}

func TestPublishWaitsAsLongAsNtfyAsks(t *testing.T) {
	for name, header := range map[string]func() string{
		"seconds": func() string { return "300" },
		"date":    func() string { return time.Now().Add(5 * time.Minute).UTC().Format(http.TimeFormat) },
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
				defer cancel()
				s := statuses(429, 200)
				s.replies[0].Header = http.Header{"Retry-After": {header()}}
				start := time.Now()
				if err := s.client().Publish(ctx, message, ""); err != nil {
					t.Fatal(err)
				}
				if waited := time.Since(start); waited != 5*time.Minute {
					t.Errorf("waited %v", waited)
				}
			})
		})
	}
}

func TestPublishDoesNotRetryWhatCannotSucceed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
		defer cancel()
		for _, code := range []int{302, 400, 401, 403, 404, 413} {
			s := statuses(code, 200)
			// Without a location, an HTTP client would not follow a redirect anyway.
			s.replies[0].Header = http.Header{"Location": {"https://other.example.com/"}}
			err := s.client().Publish(ctx, message, "")
			if status, ok := errors.AsType[*statusError](err); !ok || status.Code != code || len(s.calls) != 1 {
				t.Errorf("%d: got %v after %d attempts", code, err, len(s.calls))
			}
		}
	})
}

func TestPublishTriesOnceWithoutADeadline(t *testing.T) {
	s := statuses(503)
	if err := s.client().Publish(t.Context(), message, ""); err == nil || len(s.calls) != 1 {
		t.Errorf("got %v after %d attempts", err, len(s.calls))
	}
}

func TestPublished(t *testing.T) {
	const cached = `{"event":"open","sequence_id":"oci-open"}
{"event":"message","sequence_id":"oci-1"}
{"event":"message","sequence_id":"oci-last"}`
	for _, test := range []struct {
		id, answer string
		truncated  bool
		want       bool
		err        error
	}{
		{id: "oci-1", answer: cached, want: true},
		{id: "oci-last", answer: cached, want: true},
		{id: "oci-2", answer: cached},
		{id: "oci-open", answer: cached},
		{id: "oci-2"},
		// A line that is not from ntfy does not hide the messages after it, but a message that is
		// not found may be missing because of that line.
		{id: "oci-last", answer: "not json\n" + cached, want: true},
		{id: "oci-2", answer: "not json\n" + cached, err: errSearch},
		{id: "oci-2", answer: cached + "\n" + `{"code":42905,"http":429}` + "\n", err: errSearch},
		{id: "oci-2", answer: cached + "\n" + `{"event":"mess`, err: errSearch},
		// ntfy left out the oldest messages.
		{id: "oci-1", answer: cached, truncated: true, want: true},
		{id: "oci-2", answer: cached, truncated: true, err: errSearch},
		{id: "oci-1", answer: strings.Repeat("x", 2*maxAnswer) + "\n" + cached, err: bufio.ErrTooLong},
	} {
		s := &server{replies: []http.Response{{StatusCode: 200, Body: io.NopCloser(strings.NewReader(test.answer))}}}
		if test.truncated {
			s.replies[0].Header = http.Header{"X-Messages-Truncated": {"1"}}
		}
		got, err := s.client().Published(t.Context(), test.id)
		if !errors.Is(err, test.err) || got != test.want {
			t.Errorf("%s in %.200q, truncated %t: got %v, %v", test.id, test.answer, test.truncated, got, err)
		}
		if url := s.calls[0].url; url != "https://ntfy.example.com/example-topic/json?poll=1&since=3h" {
			t.Errorf("got %s", url)
		}
	}
}

func TestSearchDoesNotWaitForASilentServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := (&Client{Host: "ntfy.example.com", Transport: &silentServer{}}).Published(t.Context(), "oci-1")
		if waited := time.Since(start); !errors.Is(err, context.DeadlineExceeded) || waited != 5*time.Second {
			t.Errorf("waited %v, %v", waited, err)
		}
	})
}

func TestErrorsDoNotNameTheTopic(t *testing.T) {
	for _, code := range []int{0, 403} {
		_, err := statuses(code).client().Published(t.Context(), "oci-1")
		if err == nil || strings.Contains(err.Error(), "example-t") {
			t.Errorf("got %v", err)
		}
	}
	// http.Client puts an address that it cannot parse into its error.
	s := statuses(302)
	s.replies[0].Header = http.Header{"Location": {"https://ntfy.example.com:port/example-topic/json"}}
	_, err := s.client().Published(t.Context(), "oci-1")
	if status, ok := errors.AsType[*statusError](err); !ok || status.Code != 302 {
		t.Errorf("got %v", err)
	}
}
