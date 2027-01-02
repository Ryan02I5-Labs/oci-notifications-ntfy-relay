package relay_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/relay"
)

// slowOCI returns secrets after a while and never describes a managed instance.
type slowOCI struct{ secret time.Duration }

func (s slowOCI) Secret(context.Context, string) (string, error) {
	time.Sleep(s.secret)
	return "example", nil
}

func (slowOCI) ManagedInstance(ctx context.Context, _ string) (*event.ManagedInstance, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// slowSearch is an ntfy server that never answers a search and accepts a message.
type slowSearch struct{ published int }

func (s *slowSearch) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method == http.MethodGet {
		<-request.Context().Done()
	}
	if err := request.Context().Err(); err != nil {
		return nil, err
	}
	s.published++
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"example","event":"message"}`)), Request: request}, nil
}

func TestTheErrorNamesTheLostMessage(t *testing.T) {
	formatter, _ := event.NewFormatter("", time.UTC)
	refuse := roundTrip(func(request *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusForbidden, Body: http.NoBody, Request: request}, nil
	})
	r := &relay.Relay{OCI: slowOCI{}, Formatter: formatter, NtfyHost: "ntfy.example.com", Transport: refuse, Log: slog.New(slog.DiscardHandler)}
	err := r.FromOCI(t.Context(), []byte(`{"dedupeKey":"example","title":"CPU high","type":"OK_TO_FIRING","timestampEpochMillis":1}`))
	if err == nil || !strings.Contains(err.Error(), "oci-") || !strings.Contains(err.Error(), "403") {
		t.Errorf("got %v, want the sequence ID and the status", err)
	}
}

func TestASecondDeliveryIsSkipped(t *testing.T) {
	var stored [][]byte
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method == http.MethodPost {
			var published map[string]any
			if err := json.NewDecoder(request.Body).Decode(&published); err != nil {
				t.Error(err)
			}
			published["id"], published["event"] = "example", "message"
			line, _ := json.Marshal(published)
			stored = append(stored, line)
			_, _ = w.Write(line)
			return
		}
		for _, line := range stored {
			_, _ = w.Write(append(line, '\n'))
		}
	}))
	formatter, _ := event.NewFormatter("", time.UTC)
	r := &relay.Relay{
		OCI: slowOCI{}, Formatter: formatter, NtfyHost: "ntfy.example.com", Transport: server.Client().Transport,
		Log: slog.New(slog.DiscardHandler),
	}
	for range 2 {
		if err := r.FromOCI(t.Context(), []byte(`{"dedupeKey":"example","title":"CPU high","type":"OK_TO_FIRING","timestampEpochMillis":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	if len(stored) != 1 {
		t.Errorf("the topic has %d messages after two deliveries, want 1", len(stored))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestOptionalStepsLeaveTimeToPublish(t *testing.T) {
	const body = `{"eventType":"com.oraclecloud.osmh.refreshsoftwareonmanagedinstance","eventID":"1","data":{"resourceId":"example"}}`
	for _, secret := range []time.Duration{0, 5 * time.Second, 12 * time.Second} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
			defer cancel()
			formatter, _ := event.NewFormatter("", time.UTC)
			server := &slowSearch{}
			var logs strings.Builder
			r := &relay.Relay{
				OCI: slowOCI{secret}, Formatter: formatter, NtfyHost: "ntfy.example.com", Transport: server,
				Log: slog.New(slog.NewTextHandler(io.Writer(&logs), nil)),
			}
			if err := r.FromOCI(ctx, []byte(body)); err != nil || server.published != 1 {
				t.Errorf("secrets in %v each: published %d messages, %v", secret, server.published, err)
			}
			if !strings.Contains(logs.String(), "failed to enrich") {
				t.Errorf("got logs %q", logs.String())
			}
		})
	}
}
