// Package relay publishes notifications from OCI and HCP Terraform to ntfy.
package relay

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/ntfy"
)

// SignatureHeader carries the HMAC-SHA512 of an HCP Terraform notification
// (https://developer.hashicorp.com/terraform/cloud-docs/workspaces/settings/notifications#notification-authenticity).
const SignatureHeader = "X-Tfe-Notification-Signature"

// publishTime is what the optional steps before publishing leave of an invocation.
const publishTime = 10 * time.Second

// ErrUnauthorized means that a request has no valid HCP Terraform signature.
var ErrUnauthorized = errors.New("missing or invalid HCP Terraform notification signature")

// OCI provides secrets and the details of managed instances.
type OCI interface {
	Secret(ctx context.Context, name string) (string, error)
	ManagedInstance(ctx context.Context, id string) (*event.ManagedInstance, error)
}

// Relay publishes notifications to one ntfy topic. Its logs never contain a secret.
type Relay struct {
	OCI       OCI
	Formatter event.Formatter
	NtfyHost  string
	// The names of the secrets. HCPKeySecret may be empty when HCP Terraform is not used.
	TopicSecret, TokenSecret, HCPKeySecret string
	// Transport reaches ntfy; see ntfy.Client for its default.
	Transport http.RoundTripper
	// Log is required.
	Log *slog.Logger
}

// FromOCI publishes a message that OCI Notifications delivered. It skips a message that the
// topic already has.
func (r *Relay) FromOCI(ctx context.Context, body []byte) error {
	client, err := r.ntfy(ctx)
	if err != nil {
		return err
	}
	optional := ctx
	if deadline, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		optional, cancel = context.WithDeadline(ctx, deadline.Add(-publishTime))
		defer cancel()
	}
	notification := event.ParseOCI(body)
	sequenceID := notification.SequenceID()
	if sequenceID != "" {
		published, err := client.Published(optional, sequenceID)
		if err != nil {
			// A possible duplicate is better than a lost alert.
			r.Log.WarnContext(ctx, "duplicate check failed; publishing anyway", "error", err, "sequence_id", sequenceID)
		}
		if published {
			r.Log.InfoContext(ctx, "skipped redelivered notification", "sequence_id", sequenceID)
			return nil
		}
	}

	var instance *event.ManagedInstance
	if id := notification.ManagedInstanceID(); id != "" {
		if instance, err = r.OCI.ManagedInstance(optional, id); err != nil {
			r.Log.WarnContext(ctx, "failed to enrich OSMH notification", "error", err)
		}
	}
	return r.publish(ctx, client, r.Formatter.FromOCI(notification, instance), sequenceID)
}

// FromHCP publishes an HCP Terraform notification. The signatures are all values of
// SignatureHeader; anything but one valid value returns ErrUnauthorized.
func (r *Relay) FromHCP(ctx context.Context, body []byte, signatures []string) error {
	if len(signatures) != 1 {
		return ErrUnauthorized
	}
	// This needs no secret, so a request without a real signature causes no call to Vault.
	signature, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(signatures[0]), "sha512="))
	if err != nil || len(signature) != sha512.Size {
		return ErrUnauthorized
	}
	if r.HCPKeySecret == "" {
		return errors.New("no secret with the HCP Terraform key is configured")
	}
	key, err := r.OCI.Secret(ctx, r.HCPKeySecret)
	if err != nil {
		return err
	}
	if !signed(body, signature, key) {
		return ErrUnauthorized
	}
	message, err := r.Formatter.FromHCP(body)
	if err != nil {
		return err
	}
	client, err := r.ntfy(ctx)
	if err != nil {
		return err
	}
	return r.publish(ctx, client, message, "")
}

func (r *Relay) ntfy(ctx context.Context) (*ntfy.Client, error) {
	topic, err := r.OCI.Secret(ctx, r.TopicSecret)
	if err != nil {
		return nil, err
	}
	token, err := r.OCI.Secret(ctx, r.TokenSecret)
	if err != nil {
		return nil, err
	}
	return &ntfy.Client{Host: r.NtfyHost, Topic: topic, Token: token, Transport: r.Transport, Log: r.Log}, nil
}

func (r *Relay) publish(ctx context.Context, client *ntfy.Client, message event.Message, sequenceID string) error {
	if err := client.Publish(ctx, message, sequenceID); err != nil {
		// This names the lost message: the link of an HCP Terraform message has the run ID.
		return fmt.Errorf("publish %s message %q to ntfy: %w", message.Source, cmp.Or(sequenceID, message.Click, message.Title), err)
	}
	r.Log.InfoContext(ctx, "published ntfy relay message",
		"source", message.Source, "title", message.Title, "priority", message.Priority, "sequence_id", sequenceID)
	return nil
}

func signed(body, signature []byte, key string) bool {
	mac := hmac.New(sha512.New, []byte(key))
	mac.Write(body)
	return hmac.Equal(signature, mac.Sum(nil))
}
