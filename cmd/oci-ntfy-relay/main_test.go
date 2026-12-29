package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	fdk "github.com/fnproject/fdk-go"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/internal/relay"
)

// recorder is a publisher that returns err and remembers how it was called.
type recorder struct {
	err        error
	called     string
	body       string
	signatures []string
	remaining  time.Duration
}

func (r *recorder) FromOCI(ctx context.Context, body []byte) error {
	deadline, _ := ctx.Deadline()
	r.called, r.body, r.remaining = "oci", string(body), time.Until(deadline)
	return r.err
}

func (r *recorder) FromHCP(_ context.Context, body []byte, signatures []string) error {
	r.called, r.body, r.signatures = "hcp", string(body), signatures
	return r.err
}

// start serves the function on a socket, as OCI Functions does
// (https://github.com/fnproject/docs/blob/master/fn/develop/fn-format.md), and returns a
// client for it.
func start(t *testing.T, handler fdk.Handler) *http.Client {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the FDK cannot listen on a Windows path")
	}
	folder, err := os.MkdirTemp("", "fn") // t.TempDir can exceed the length limit of a socket path.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	socket := filepath.Join(folder, "fn.sock")
	t.Setenv("FN_FORMAT", "http-stream")
	t.Setenv("FN_LISTENER", "unix:"+socket)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go fdk.HandleContext(ctx, handler)
	for range 100 {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}
}

func invoke(t *testing.T, client *http.Client, headers map[string]string) (*http.Response, string, error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://function/call", strings.NewReader("example body"))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return response, strings.TrimSpace(string(body)), err
}

func TestInvocations(t *testing.T) {
	direct := map[string]string{"Fn-Deadline": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	gateway := map[string]string{
		"Fn-Intent": "httprequest", "Fn-Http-Request-Url": "/any/route", "Fn-Http-Method": "POST",
		"Fn-Http-H-X-Tfe-Notification-Signature": "example-signature",
	}
	for name, test := range map[string]struct {
		headers map[string]string
		err     error
		called  string
		body    string // The response; empty when the invocation has to fail.
		status  string
	}{
		"direct": {headers: direct, called: "oci", body: `{"ok":true}`},
		"direct with an HTTP intent": {
			headers: map[string]string{"Fn-Intent": "httprequest"}, called: "oci", body: `{"ok":true}`, status: "200",
		},
		"gateway": {headers: gateway, called: "hcp", body: `{"ok":true}`, status: "200"},
		"gateway without an intent": {
			headers: map[string]string{"Fn-Http-Request-Url": "/any/route"}, called: "hcp", body: `{"ok":true}`,
		},
		"unauthorized":   {headers: gateway, err: relay.ErrUnauthorized, called: "hcp", body: `{"error":"unauthorized","ok":false}`, status: "401"},
		"direct failed":  {headers: direct, err: errors.New("ntfy is down"), called: "oci"},
		"gateway failed": {headers: gateway, err: errors.New("ntfy is down"), called: "hcp"},
	} {
		t.Run(name, func(t *testing.T) {
			fake := &recorder{err: test.err}
			var logs bytes.Buffer
			client := start(t, handler(func() (publisher, error) { return fake, nil }, newLogger(&logs, "")))
			response, body, err := invoke(t, client, test.headers)
			if test.body == "" {
				if err == nil {
					t.Errorf("a failed invocation got the response %s %q", response.Status, body)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if body != test.body || response.Header.Get("Fn-Http-Status") != test.status {
				t.Errorf("got %q with status %q", body, response.Header.Get("Fn-Http-Status"))
			}
			if fake.called != test.called || fake.body != "example body" {
				t.Errorf("called %s with %q", fake.called, fake.body)
			}
			if name == "gateway" && (len(fake.signatures) != 1 || fake.signatures[0] != "example-signature") {
				t.Errorf("got signatures %q", fake.signatures)
			}
			if name == "direct" && (fake.remaining < 50*time.Minute || fake.remaining > time.Hour-logTime) {
				t.Errorf("got a deadline in %v for an invocation of one hour", fake.remaining)
			}
			if name == "direct with an HTTP intent" && (fake.remaining <= 0 || fake.remaining > defaultTime-logTime) {
				t.Errorf("got a deadline in %v without one from the platform", fake.remaining)
			}
			if logged := strings.Contains(logs.String(), "ntfy-relay handler error"); logged != (test.err != nil) {
				t.Errorf("got logs %q", logs.String())
			}
		})
	}
}

func TestWrongConfigurationFailsTheInvocation(t *testing.T) {
	var logs bytes.Buffer
	log := newLogger(&logs, "")
	settings := map[string]string{"NTFY_HOST": "ntfy.example.com", "OCI_VAULT_ID": " "}
	client := start(t, handler(func() (publisher, error) {
		return newRelay(func(name string) string { return settings[name] }, log)
	}, log))
	if response, body, err := invoke(t, client, nil); err == nil {
		t.Errorf("got the response %s %q", response.Status, body)
	}
	if want := "missing configuration: OCI_VAULT_ID, NTFY_TOPIC_SECRET_NAME, NTFY_TOKEN_SECRET_NAME"; !strings.Contains(logs.String(), want) {
		t.Errorf("got logs %q", logs.String())
	}
}

func TestLogLevel(t *testing.T) {
	for level, want := range map[string]slog.Level{"": slog.LevelInfo, "debug": slog.LevelDebug, " DEBUG ": slog.LevelDebug, "loud": slog.LevelInfo} {
		log := newLogger(io.Discard, level)
		if !log.Enabled(t.Context(), want) || log.Enabled(t.Context(), want-1) {
			t.Errorf("%q: the level is not %s", level, want)
		}
	}
}
