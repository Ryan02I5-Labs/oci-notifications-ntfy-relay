package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	fdk "github.com/fnproject/fdk-go"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/relay"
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
// (https://github.com/fnproject/docs/blob/master/fn/develop/fn-format.md).
func start(t *testing.T, handler fdk.Handler) *function {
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
	done := make(chan struct{}, 1)
	go fdk.HandleContext(ctx, fdk.HandlerFunc(func(ctx context.Context, in io.Reader, out io.Writer) {
		defer func() { done <- struct{}{} }()
		handler.Serve(ctx, in, out)
	}))
	for range 100 {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return &function{done: done, client: &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}}
}

// function is a served function. It sends to done at the end of each invocation, so that a
// test can then read what the invocation wrote.
type function struct {
	client *http.Client
	done   chan struct{}
}

// invoke returns the body of the response and the status that it sets for API Gateway.
func (f *function) invoke(t *testing.T, headers map[string]string) (body, status string, err error) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://function/call", strings.NewReader("example body"))
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := f.client.Do(request)
	select {
	case <-f.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the function was not invoked")
	}
	if err != nil {
		return "", "", err
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	return strings.TrimSpace(string(content)), response.Header.Get("Fn-Http-Status"), err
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
			served := start(t, handler(func() (publisher, error) { return fake, nil }, newLogger(&logs, "")))
			begin := time.Now()
			body, status, err := served.invoke(t, test.headers)
			if test.body == "" {
				if err == nil {
					t.Errorf("a failed invocation got the response %q", body)
				}
				if took := time.Since(begin); took < flushTime {
					t.Errorf("the invocation failed after %v, too soon for its log entry", took)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if body != test.body || status != test.status {
				t.Errorf("got %q with status %q", body, status)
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

// A request that breaks off must not be published in part or reported as a success.
func TestUnreadableRequestFailsTheInvocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &recorder{}
		var logs, out bytes.Buffer
		defer func() {
			if err, _ := recover().(error); !errors.Is(err, http.ErrAbortHandler) {
				t.Errorf("got the panic %v, want one that closes the connection", err)
			}
			if fake.called != "" || out.Len() > 0 {
				t.Errorf("called %q and answered %q", fake.called, out.String())
			}
			if !strings.Contains(logs.String(), "read the request: connection reset") {
				t.Errorf("got logs %q", logs.String())
			}
		}()
		in := io.MultiReader(strings.NewReader("exam"), iotest.ErrReader(errors.New("connection reset")))
		handler(func() (publisher, error) { return fake, nil }, newLogger(&logs, ""))(t.Context(), in, &out)
	})
}

func TestWrongConfigurationFailsTheInvocation(t *testing.T) {
	var logs bytes.Buffer
	log := newLogger(&logs, "")
	settings := map[string]string{"NTFY_HOST": "ntfy.example.com", "OCI_VAULT_ID": " "}
	served := start(t, handler(func() (publisher, error) {
		return newRelay(func(name string) string { return settings[name] }, log)
	}, log))
	if body, _, err := served.invoke(t, nil); err == nil {
		t.Errorf("got the response %q", body)
	}
	if want := "missing configuration: OCI_VAULT_ID, NTFY_TOPIC_SECRET_NAME, NTFY_TOKEN_SECRET_NAME"; !strings.Contains(logs.String(), want) {
		t.Errorf("got logs %q", logs.String())
	}
	if want := `"version":"dev"`; !strings.Contains(logs.String(), want) {
		t.Errorf("got logs %q, want %s in them", logs.String(), want)
	}
}

// setIdentity makes up the identity that OCI Functions gives a function. Reading it needs no network.
func setIdentity(t *testing.T) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	claims := fmt.Sprintf(`{"exp":%d,"res_tenant":"example-tenancy"}`, time.Now().Add(time.Hour).Unix())
	t.Setenv("OCI_RESOURCE_PRINCIPAL_VERSION", "2.2")
	t.Setenv("OCI_RESOURCE_PRINCIPAL_REGION", "ap-osaka-1")
	t.Setenv("OCI_RESOURCE_PRINCIPAL_RPST", encode([]byte(`{"alg":"RS256"}`))+"."+encode([]byte(claims))+".example")
	t.Setenv("OCI_RESOURCE_PRINCIPAL_PRIVATE_PEM", string(pem.EncodeToMemory(
		&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
}

// Each setting must reach the field that it is for.
func TestSettings(t *testing.T) {
	setIdentity(t)
	settings := map[string]string{
		"OCI_VAULT_ID": "example-vault", "NTFY_HOST": " ntfy.example.com ",
		"NTFY_TOPIC_SECRET_NAME": "topic-name", "NTFY_TOKEN_SECRET_NAME": "token-name",
		"HCP_TERRAFORM_NOTIFICATION_SECRET_NAME": "hcp-name",
		"TZ":                                     ":Asia/Tokyo", "NTFY_LANGUAGE": "zh-Hans",
	}
	r, err := newRelay(func(name string) string { return settings[name] }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	got := []string{r.NtfyHost, r.TopicSecret, r.TokenSecret, r.HCPKeySecret}
	if want := []string{"ntfy.example.com", "topic-name", "token-name", "hcp-name"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	text := r.Formatter.FromOCI(event.ParseOCI([]byte(`{"title":"CPU","body":"high","timestamp":"2026-10-29T04:00:00Z"}`)), nil).Text
	if want := "时间：2026-10-29 13:00:00 JST"; !strings.Contains(text, want) {
		t.Errorf("got %q, want %q in it", text, want)
	}
}

func TestUnknownTimeZoneIsUTC(t *testing.T) {
	setIdentity(t)
	var logs bytes.Buffer
	r, err := newRelay(func(name string) string {
		switch name {
		case "TZ":
			return "Example/Nowhere"
		case "NTFY_LANGUAGE":
			return "en"
		default:
			return "example"
		}
	}, newLogger(&logs, ""))
	if err != nil {
		t.Fatal(err)
	}
	text := r.Formatter.FromOCI(event.ParseOCI([]byte(`{"title":"CPU","body":"high","timestamp":"2026-10-29T13:00:00+09:00"}`)), nil).Text
	if want := "time: 2026-10-29 04:00:00 UTC"; !strings.Contains(text, want) {
		t.Errorf("got %q, want %q in it", text, want)
	}
	if !strings.Contains(logs.String(), "unknown TZ") || !strings.Contains(logs.String(), "Example/Nowhere") {
		t.Errorf("got logs %q", logs.String())
	}
}

func TestMissingIdentityIsAnError(t *testing.T) {
	t.Setenv("OCI_RESOURCE_PRINCIPAL_VERSION", "")
	r, err := newRelay(func(name string) string {
		if name == "TZ" {
			return "UTC"
		}
		return "example"
	}, slog.New(slog.DiscardHandler))
	if r != nil || err == nil || !strings.Contains(err.Error(), "get the function's identity") {
		t.Errorf("newRelay() = %v, %v, want an error about the identity", r, err)
	}
}

func TestHostWithASchemeIsRefused(t *testing.T) {
	_, err := newRelay(func(name string) string {
		if name == "NTFY_HOST" {
			return "https://ntfy.example.com"
		}
		return "example"
	}, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "NTFY_HOST") {
		t.Errorf("newRelay() = %v, want an error about NTFY_HOST", err)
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
