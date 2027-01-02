package relay_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/relay"
)

var errVault = errors.New("the vault is unavailable")

// brokenVault returns every secret except one.
type brokenVault struct{ broken string }

func (v brokenVault) Secret(_ context.Context, name string) (string, error) {
	if name == v.broken {
		return "", errVault
	}
	return secretValues[name], nil
}

func (brokenVault) ManagedInstance(context.Context, string) (*event.ManagedInstance, error) {
	return nil, errors.New("not expected")
}

// noNetwork fails the test for any request to ntfy.
type noNetwork struct{ t *testing.T }

func (n noNetwork) RoundTrip(request *http.Request) (*http.Response, error) {
	n.t.Errorf("unexpected request: %s", request.Method)
	return nil, errors.New("not expected")
}

// An unreadable secret must not look like a wrong signature: the function answers that with
// 401, which OCI counts as a successful invocation, and the message would be lost unnoticed.
func TestUnreadableSecretIsAFailure(t *testing.T) {
	body := []byte(`{"workspace_name":"example","notifications":[{"trigger":"run:errored","run_status":"errored"}]}`)
	mac := hmac.New(sha512.New, []byte(secretValues["hcp-name"]))
	mac.Write(body)
	signatures := []string{hex.EncodeToString(mac.Sum(nil))}
	formatter, _ := event.NewFormatter("en", time.UTC)

	for name, test := range map[string]struct {
		hcp    bool
		broken string
	}{
		"OCI topic": {broken: "topic-name"},
		"OCI token": {broken: "token-name"},
		"HCP key":   {hcp: true, broken: "hcp-name"},
		"HCP topic": {hcp: true, broken: "topic-name"},
		"HCP token": {hcp: true, broken: "token-name"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &relay.Relay{
				OCI: brokenVault{test.broken}, Formatter: formatter, NtfyHost: "ntfy.example.com",
				TopicSecret: "topic-name", TokenSecret: "token-name", HCPKeySecret: "hcp-name",
				Transport: noNetwork{t}, Log: slog.New(slog.DiscardHandler),
			}
			var err error
			if test.hcp {
				err = r.FromHCP(t.Context(), body, signatures)
			} else {
				err = r.FromOCI(t.Context(), body)
			}
			if !errors.Is(err, errVault) || errors.Is(err, relay.ErrUnauthorized) {
				t.Errorf("got %v, want the error of the vault", err)
			}
		})
	}

	t.Run("HCP key not configured", func(t *testing.T) {
		// Without an OCI client, a call to Vault would panic.
		err := (&relay.Relay{}).FromHCP(t.Context(), body, signatures)
		if err == nil || errors.Is(err, relay.ErrUnauthorized) {
			t.Errorf("got %v, want an error about the configuration", err)
		}
	})
}
