// Package ntfy publishes messages to one ntfy topic.
package ntfy

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	crand "crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
)

const (
	// maxTitle is the longest title in bytes that ntfy accepts (messageTitleSizeLimit,
	// https://github.com/binwiederhier/ntfy/blob/v2.40.0/server/config.go).
	maxTitle = 1024
	// maxBody is the longest JSON in bytes that ntfy accepts: twice its default message size
	// (transformBodyJSON in https://github.com/binwiederhier/ntfy/blob/v2.40.0/server/server.go).
	// It is one less because ntfy before 2.39 refuses a body of exactly that size
	// (Peek in https://github.com/binwiederhier/ntfy/blob/v2.38.4/util/peek.go).
	maxBody = 2*4096 - 1
	// maxClick is the longest URL in JSON that is sent. It leaves room in maxBody for a title and a text.
	maxClick = 2048
	// maxAnswer is more than ntfy's answer to a message, which repeats the message. It also limits
	// one message in the answer to a search.
	maxAnswer = 64 * 1024
	// searchWindow covers the two hours for which OCI Notifications retries by default
	// (https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationoverview.htm).
	// ntfy caches messages for 12 hours by default (https://docs.ntfy.sh/config/).
	searchWindow = "3h"

	searchTimeout  = 5 * time.Second
	publishTimeout = 15 * time.Second
	// lastAttempt is the least time that is worth another attempt. A search before the attempt
	// leaves this much.
	lastAttempt = 5 * time.Second
	// lastSearch is what an attempt leaves of the time for a search after it.
	lastSearch  = 2 * time.Second
	firstWait   = 2 * time.Second
	longestWait = time.Minute
)

// Client publishes to one topic. Its errors never contain the topic or the token.
type Client struct {
	// Host is the server's name without a scheme; the client always uses HTTPS.
	Host  string
	Topic string
	Token string
	// Transport is, when nil, http.DefaultTransport with health checks.
	Transport http.RoundTripper
	// Log receives a warning for every attempt that is followed by another one. It is
	// slog.Default when nil.
	Log *slog.Logger
}

// defaultTransport checks a silent HTTP/2 connection and closes it when it is dead. Without the
// check a request that times out leaves the connection open, and every retry would use it again
// (https://pkg.go.dev/net/http#HTTP2Config). Both times together are shorter than publishTimeout.
var defaultTransport = healthChecked(http.DefaultTransport.(*http.Transport))

func healthChecked(base *http.Transport) *http.Transport {
	transport := base.Clone()
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 5 * time.Second}
	return transport
}

// errRequest means that no request can be made from the settings.
var errRequest = errors.New("invalid ntfy host")

// errSearch means that the search did not get all messages, so a missing message proves nothing.
var errSearch = errors.New("the answer to the search is incomplete or not from ntfy")

// errAnswer means that something other than ntfy answered, for example a proxy with a page of its own.
var errAnswer = errors.New("the answer does not confirm the message; is NTFY_HOST an ntfy server?")

// statusError is an answer from ntfy other than success.
type statusError struct {
	Code int
	// Reason is ntfy's own error code, such as 42908 for a used up daily quota, or 0
	// (https://github.com/binwiederhier/ntfy/blob/v2.40.0/server/errors.go).
	Reason     int
	retryAfter time.Duration
}

func (e *statusError) Error() string {
	text := fmt.Sprintf("ntfy answered %d %s", e.Code, http.StatusText(e.Code))
	if e.Reason != 0 {
		text += fmt.Sprintf(" (code %d)", e.Reason)
	}
	return text
}

// Published reports whether the topic's cache holds a message with this sequence ID
// (https://docs.ntfy.sh/subscribe/api/#poll-for-messages). ntfy sends the oldest message first. When
// the visitor's bandwidth is used up on the way, an error follows in place of the newer messages
// (https://github.com/binwiederhier/ntfy/blob/v2.40.0/server/server.go#L1754-L1761). When the messages
// have more than 10 MB, ntfy drops the oldest ones and says so in a header
// (https://docs.ntfy.sh/subscribe/api/).
func (c *Client) Published(ctx context.Context, sequenceID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	response, err := c.do(ctx, http.MethodGet, "/"+url.PathEscape(c.Topic)+"/json?poll=1&since="+searchWindow, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = response.Body.Close() }()

	complete := response.Header.Get("X-Messages-Truncated") == ""
	lines := bufio.NewScanner(response.Body)
	lines.Buffer(nil, maxAnswer)
	for lines.Scan() {
		var message struct {
			Event      string `json:"event"`
			SequenceID string `json:"sequence_id"`
		}
		if len(bytes.TrimSpace(lines.Bytes())) == 0 {
			continue
		}
		if json.Unmarshal(lines.Bytes(), &message) != nil || message.Event == "" {
			complete = false
		} else if message.Event == "message" && message.SequenceID == sequenceID {
			return true, nil
		}
	}
	if err := lines.Err(); err != nil {
		return false, withoutURL(err)
	}
	if !complete {
		return false, errSearch
	}
	return false, nil
}

// Publish sends the message. While ntfy is unreachable, overloaded or failing, it tries
// again with growing pauses, as long as the context's deadline leaves time for another
// attempt; without a deadline it tries once.
//
// ntfy may have the message although its answer was lost. Every attempt has the same sequence
// ID, a random one if none is given, but ntfy stores each of them; replacing the earlier
// notification is up to the client, and not every client does
// (https://docs.ntfy.sh/publish/#updating-deleting-notifications). So after such a failure
// Publish looks for the message before each further attempt and before it gives up. A search
// that finds nothing does not end this, because ntfy can still be storing the message. If the
// search fails, Publish sends the message again: a duplicate is better than a lost alert.
func (c *Client) Publish(ctx context.Context, message event.Message, sequenceID string) error {
	log := cmp.Or(c.Log, slog.Default())
	deadline, retry := ctx.Deadline()
	if retry && sequenceID == "" {
		sequenceID = crand.Text()
	}
	body, err := c.encode(message, sequenceID)
	if err != nil {
		return err
	}
	unclear := false // Whether ntfy may have the message from an earlier attempt.
	for wait := firstWait; ; wait = min(2*wait, longestWait) {
		err := c.publishOnce(ctx, body)
		final := err != nil && !temporary(err)
		if err == nil || !retry || final && !unclear {
			return err
		}
		unclear = unclear || mayHaveArrived(err)
		pause := jitter(wait)
		if status, ok := errors.AsType[*statusError](err); ok {
			pause = max(pause, status.retryAfter)
		}
		giveUp := final || time.Until(deadline) < pause+lastAttempt
		searchUntil := deadline
		if !giveUp {
			searchUntil = deadline.Add(-lastAttempt)
			log.WarnContext(ctx, "ntfy did not confirm the message; trying again", "error", err, "wait", pause.String())
			select {
			case <-ctx.Done():
				return fmt.Errorf("stopped retrying: %w", err)
			case <-time.After(pause):
			}
		}
		if unclear {
			search, cancel := context.WithDeadline(ctx, searchUntil)
			published, searchErr := c.Published(search, sequenceID)
			cancel()
			if published {
				return nil
			}
			if searchErr != nil {
				log.WarnContext(ctx, "could not check whether ntfy has the message", "error", searchErr)
			}
		}
		if giveUp {
			return fmt.Errorf("gave up retrying: %w", err)
		}
	}
}

// encode returns the JSON of a message. It shortens the title and the text to what ntfy accepts, and
// leaves out a link that is too long or not HTTPS.
func (c *Client) encode(message event.Message, sequenceID string) ([]byte, error) {
	// JSON carries UTF-8 titles as they are; a Title header would need RFC 2047 encoding
	// (https://docs.ntfy.sh/publish/#publish-as-json).
	fields := map[string]any{
		"topic":    c.Topic,
		"title":    cut(message.Title, maxTitle),
		"message":  message.Text,
		"tags":     []string{message.Tag},
		"priority": message.Priority,
	}
	optional := map[string]string{"sequence_id": sequenceID}
	if link, err := json.Marshal(message.Click); err == nil && len(link) <= maxClick && strings.HasPrefix(message.Click, "https://") {
		optional["click"] = message.Click
	}
	body, err := marshal(fields, optional)
	// Quotes, line breaks and control characters grow in JSON, to at most six times their
	// size, so a text within ntfy's message size can still make the JSON too long.
	for text := message.Text; err == nil && len(body) > maxBody && text != ""; {
		text = cut(text, max(0, len(text)-(len(body)-maxBody+5)/6))
		fields["message"] = text
		body, err = marshal(fields, optional)
	}
	return body, err
}

func (c *Client) publishOnce(ctx context.Context, body []byte) error {
	timeout := publishTimeout
	if deadline, ok := ctx.Deadline(); ok {
		left := time.Until(deadline)
		timeout = min(timeout, max(left-lastSearch, left/2))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, err := c.do(ctx, http.MethodPost, "/", body)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	// ntfy answers with the message that it published (https://docs.ntfy.sh/subscribe/api/#json-message-format).
	var published struct {
		ID    string `json:"id"`
		Event string `json:"event"`
	}
	err = json.NewDecoder(io.LimitReader(response.Body, maxAnswer)).Decode(&published)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Any other error than these comes from the connection and says nothing about the server.
	_, syntax := errors.AsType[*json.SyntaxError](err)
	_, kind := errors.AsType[*json.UnmarshalTypeError](err)
	if err != nil && !errors.Is(err, io.EOF) && !syntax && !kind {
		return fmt.Errorf("ntfy's answer broke off: %w", err)
	}
	if err != nil || published.Event != "message" || published.ID == "" {
		return errAnswer
	}
	return nil
}

// do sends one request and returns the response only when its status is 2xx.
func (c *Client) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, "https://"+c.Host+path, bytes.NewReader(body))
	if err != nil {
		return nil, errRequest
	}
	request.Header.Set("Authorization", "Bearer "+c.Token)
	client := http.Client{
		Transport: c.transport(),
		// A redirect means that the host is wrong. Following it could turn the POST into a GET
		// and report a message that was never published.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, withoutURL(err)
	}
	if response.StatusCode/100 != 2 {
		defer func() { _ = response.Body.Close() }()
		// Only the number is kept, because the texts could contain the topic.
		var problem struct {
			Code int `json:"code"`
		}
		_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&problem)
		return nil, &statusError{Code: response.StatusCode, Reason: problem.Code, retryAfter: retryAfter(response.Header.Get("Retry-After"))}
	}
	return response, nil
}

func (c *Client) transport() http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	return defaultTransport
}

// retryAfter reads a number of seconds or a date
// (https://www.rfc-editor.org/rfc/rfc9110#field.retry-after). It is zero for anything else.
func retryAfter(value string) time.Duration {
	if seconds, err := strconv.Atoi(value); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return time.Until(date)
	}
	return 0
}

// temporary reports whether the same request can succeed later. A refused token, topic or
// message cannot; it needs someone to fix the configuration.
func temporary(err error) bool {
	if errors.Is(err, errRequest) {
		return false
	}
	status, ok := errors.AsType[*statusError](err)
	if !ok {
		return true
	}
	return status.Code >= 500 || status.Code == http.StatusTooManyRequests || status.Code == http.StatusRequestTimeout
}

// mayHaveArrived reports whether ntfy may have the message although the attempt failed. A 429
// refuses the message, and a 408 means that the request did not arrive completely
// (https://www.rfc-editor.org/rfc/rfc9110#section-15.5.9). A 5xx is unclear, because a proxy
// can answer it after ntfy got the message.
func mayHaveArrived(err error) bool {
	status, ok := errors.AsType[*statusError](err)
	return !ok || status.Code >= 500
}

// jitter returns between half of the pause and all of it, so that functions that failed
// together do not retry together.
func jitter(pause time.Duration) time.Duration {
	return pause/2 + rand.N(pause/2) //nolint:gosec // Spreads load; it protects nothing.
}

// withoutURL drops the URL that net/http puts into its errors, because its path is the topic.
func withoutURL(err error) error {
	if wrapped, ok := errors.AsType[*url.Error](err); ok {
		return wrapped.Err
	}
	return err
}

// marshal adds the optional fields that have a value and returns the JSON. HTML escaping is
// off because it would make URLs longer for no benefit.
func marshal(fields map[string]any, optional map[string]string) ([]byte, error) {
	for name, value := range optional {
		if value != "" {
			fields[name] = value
		}
	}
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(fields)
	return body.Bytes(), err
}

// cut shortens a text to a number of bytes without splitting a character.
func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
