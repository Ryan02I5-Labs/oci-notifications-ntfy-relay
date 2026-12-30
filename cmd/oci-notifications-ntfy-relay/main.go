// Command oci-notifications-ntfy-relay is an OCI Function that publishes OCI and HCP Terraform
// notifications to ntfy.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strings"
	"time"
	_ "time/tzdata" // A minimal image has no time zone database.

	fdk "github.com/fnproject/fdk-go"
	"github.com/oracle/oci-go-sdk/v65/common/auth"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/ociapi"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/relay"
)

// version is set at build time (Dockerfile).
var version = "dev"

type publisher interface {
	FromOCI(ctx context.Context, body []byte) error
	FromHCP(ctx context.Context, body []byte, signatures []string) error
}

func main() {
	log := newLogger(os.Stderr, os.Getenv("LOG_LEVEL"))
	// Each invocation sets up its own relay. That needs no network, logs a wrong setting with
	// the invocation, and does not keep a failure for the next one.
	fdk.Handle(handler(func() (publisher, error) { return newRelay(os.Getenv, log) }, log))
}

const (
	// logTime is left at the end of an invocation to log why it failed.
	logTime = 2 * time.Second
	// flushTime passes between that log entry and the failure. Fn stops reading the container's log
	// as soon as the connection closes, so an entry written just before can be lost
	// (hotSlot.dispatch in https://github.com/fnproject/fn/blob/master/api/agent/agent.go).
	flushTime = logTime / 2
	// defaultTime is the default timeout of a function. It applies if the platform gives no deadline
	// (https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionscustomizing.htm).
	defaultTime = 30 * time.Second
)

func handler(setup func() (publisher, error), log *slog.Logger) fdk.HandlerFunc {
	return func(ctx context.Context, in io.Reader, out io.Writer) {
		deadline, ok := ctx.Deadline()
		if !ok {
			deadline = time.Now().Add(defaultTime)
		}
		work, cancel := context.WithDeadline(ctx, deadline.Add(-logTime))
		defer cancel()
		err := handle(work, setup, in)
		if err != nil {
			log.ErrorContext(ctx, "ntfy-relay handler error", "error", err)
		}
		switch {
		case err == nil:
			respond(out, http.StatusOK, map[string]any{"ok": true})
		case errors.Is(err, relay.ErrUnauthorized):
			respond(out, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		default:
			// The FDK always reports success (https://github.com/fnproject/fdk-go/issues/43).
			// Closing the connection without a response makes the invocation fail.
			time.Sleep(flushTime)
			panic(http.ErrAbortHandler)
		}
	}
}

func handle(ctx context.Context, setup func() (publisher, error), in io.Reader) error {
	r, err := setup()
	if err != nil {
		return err
	}
	body, err := io.ReadAll(in)
	if err != nil {
		return fmt.Errorf("read the request: %w", err)
	}
	// Only API Gateway sets the request URL. Such a request comes from the internet, so it
	// must be signed, whatever its route.
	call := fdk.GetContext(ctx)
	url := call.Header().Get("Fn-Http-Request-Url")
	if gateway, ok := call.(fdk.HTTPContext); ok {
		url = cmp.Or(gateway.RequestURL(), url)
	}
	if url != "" {
		return r.FromHCP(ctx, body, call.Header().Values(relay.SignatureHeader))
	}
	return r.FromOCI(ctx, body)
}

func respond(out io.Writer, status int, body map[string]any) {
	fdk.SetHeader(out, "Content-Type", "application/json")
	fdk.WriteStatus(out, status)
	_ = json.NewEncoder(out).Encode(body) // The FDK buffers the response.
}

// newRelay reads the function configuration, which OCI Functions passes as environment variables.
func newRelay(getenv func(string) string, log *slog.Logger) (*relay.Relay, error) {
	setting := func(name string) string { return strings.TrimSpace(getenv(name)) }
	var missing []string
	required := func(name string) string {
		value := setting(name)
		if value == "" {
			missing = append(missing, name)
		}
		return value
	}
	vaultID := required("OCI_VAULT_ID")
	r := &relay.Relay{
		NtfyHost:     required("NTFY_HOST"),
		TopicSecret:  required("NTFY_TOPIC_SECRET_NAME"),
		TokenSecret:  required("NTFY_TOKEN_SECRET_NAME"),
		HCPKeySecret: setting("HCP_TERRAFORM_NOTIFICATION_SECRET_NAME"),
		Log:          log,
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing configuration: %s", strings.Join(missing, ", "))
	}
	if strings.Contains(r.NtfyHost, "/") {
		return nil, errors.New("NTFY_HOST must be a host name without https:// or a path")
	}

	// A leading ":" is POSIX's implementation-defined form of TZ.
	zone, err := time.LoadLocation(strings.TrimPrefix(setting("TZ"), ":"))
	if err != nil {
		log.Warn("unknown TZ; showing times in UTC", "tz", setting("TZ"))
		zone = time.UTC
	}
	var known bool
	if r.Formatter, known = event.NewFormatter(setting("NTFY_LANGUAGE"), zone); !known {
		log.Warn("unknown NTFY_LANGUAGE; showing messages in English", "language", setting("NTFY_LANGUAGE"))
	}

	identity, err := auth.ResourcePrincipalConfigurationProvider()
	if err != nil {
		return nil, fmt.Errorf("get the function's identity: %w", err)
	}
	if r.OCI, err = ociapi.New(identity, vaultID, nil, log); err != nil {
		return nil, err
	}
	return r, nil
}

func newLogger(out io.Writer, level string) *slog.Logger {
	threshold := slog.LevelInfo
	if strings.EqualFold(strings.TrimSpace(level), "DEBUG") {
		threshold = slog.LevelDebug
	}
	// On a GENERIC_X86_ARM application the architecture shows that the function runs on both
	// (https://docs.oracle.com/en-us/iaas/Content/Functions/Tasks/functionsspecifyingcomputearchitectures.htm).
	return slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: threshold})).With("version", version, "architecture", runtime.GOARCH)
}
