package ociapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
)

// replies answers one status per request, and the last one again after that. A status of 0
// is a refused connection.
type replies struct {
	codes []int
	calls int
}

func (r *replies) RoundTrip(request *http.Request) (*http.Response, error) {
	code := r.codes[min(r.calls, len(r.codes)-1)]
	r.calls++
	if code == 0 {
		return nil, errors.New("connection refused")
	}
	body := `{"code":"TooManyRequests","message":"example"}`
	if code == http.StatusOK {
		body = `{"secretId":"id","versionNumber":1,"secretBundleContent":{"contentType":"BASE64","content":"dG9waWM="}}`
	}
	return &http.Response{
		StatusCode: code, Request: request, Body: io.NopCloser(strings.NewReader(body)),
		Header: http.Header{"Content-Type": {"application/json"}},
	}, nil
}

// newIdentity returns an OCI identity with a new key, so that the SDK signs its requests.
func newIdentity(t *testing.T) common.ConfigurationProvider {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return common.NewRawConfigurationProvider("tenancy", "user", "ap-osaka-1", "fingerprint", string(block), nil)
}

// silent accepts requests but never answers. The SDK can still send one when its caller has
// given up, so the count is atomic.
type silent struct{ calls atomic.Int32 }

func (s *silent) RoundTrip(request *http.Request) (*http.Response, error) {
	s.calls.Add(1)
	<-request.Context().Done()
	return nil, request.Context().Err()
}

func TestSilentServices(t *testing.T) {
	identity := newIdentity(t)
	synctest.Test(t, func(t *testing.T) {
		network := &silent{}
		client, err := New(identity, "vault", network, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
		defer cancel()
		if _, err := client.Secret(ctx, "name"); err == nil || network.calls.Load() < 2 {
			t.Errorf("a request without an answer was not tried again: %d calls, %v", network.calls.Load(), err)
		}

		start := time.Now()
		_, err = client.ManagedInstance(t.Context(), "id")
		if waited := time.Since(start); err == nil || waited != 10*time.Second {
			t.Errorf("waited %v for details that are optional, %v", waited, err)
		}
	})
}

// answer is a service that gives every request the same body.
type answer string

func (a answer) RoundTrip(request *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK, Request: request, Body: io.NopCloser(strings.NewReader(string(a))),
		Header: http.Header{"Content-Type": {"application/json"}},
	}, nil
}

// Anyone can sign a request with an empty key, so a secret without a value must be an error.
func TestSecretWithoutAValue(t *testing.T) {
	identity := newIdentity(t)
	for name, test := range map[string]struct{ body, want string }{
		"empty":        {`{"secretBundleContent":{"contentType":"BASE64","content":""}}`, "secret name is empty"},
		"white space":  {`{"secretBundleContent":{"contentType":"BASE64","content":"IAo="}}`, "secret name is empty"},
		"not base64":   {`{"secretBundleContent":{"contentType":"BASE64","content":"example!"}}`, "secret name is not valid base64"},
		"no content":   {`{"secretBundleContent":{"contentType":"BASE64"}}`, "secret name has no base64 content"},
		"another type": {`{"secretBundleContent":{"contentType":"EXAMPLE","content":"dG9waWM="}}`, "secret name has no base64 content"},
		"no bundle":    {`{"secretId":"id"}`, "secret name has no base64 content"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			client, err := New(identity, "vault", answer(test.body), slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			// The whole error is compared because it must not contain the value.
			if value, err := client.Secret(ctx, "name"); value != "" || err == nil || err.Error() != test.want {
				t.Errorf("got %q, %v, want the error %q", value, err, test.want)
			}
		})
	}
}

func TestSecretRetries(t *testing.T) {
	identity := newIdentity(t)
	for name, test := range map[string]struct {
		codes    []int
		attempts int // 0 means until the deadline.
		ok       bool
	}{
		"back after an outage": {codes: []int{0, 503, 429, 500, 0, 503, 503, 503, 503, 503, 200}, attempts: 11, ok: true},
		"not allowed":          {codes: []int{404, 200}, attempts: 1},
		"no end of the outage": {codes: []int{503}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 50*time.Minute)
				defer cancel()
				var logs bytes.Buffer
				network := &replies{codes: test.codes}
				client, err := New(identity, "vault", network, slog.New(slog.NewTextHandler(&logs, nil)))
				if err != nil {
					t.Fatal(err)
				}
				value, err := client.Secret(ctx, "name")
				if ok := err == nil && value == "topic"; ok != test.ok {
					t.Errorf("got %q, %v", value, err)
				}
				if ctx.Err() != nil {
					t.Error("the deadline passed")
				}
				if test.attempts == 0 && network.calls < 90 || test.attempts > 0 && network.calls != test.attempts {
					t.Errorf("got %d attempts", network.calls)
				}
				retries := network.calls - 1
				if test.attempts == 0 {
					retries++ // The last attempt is logged too; its error is not returned.
				}
				if got := strings.Count(logs.String(), "level=WARN"); got != retries {
					t.Errorf("got %d warnings for %d attempts", got, network.calls)
				}
			})
		})
	}
}
