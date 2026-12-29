package relay_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/internal/relay"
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
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: request}, nil
}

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
