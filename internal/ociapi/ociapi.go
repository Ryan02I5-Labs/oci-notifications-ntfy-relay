// Package ociapi reads what the relay needs from OCI: secrets and managed instances.
package ociapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/oracle/oci-go-sdk/v65/common"
	"github.com/oracle/oci-go-sdk/v65/osmanagementhub"
	"github.com/oracle/oci-go-sdk/v65/secrets"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
)

const (
	requestTimeout = 8 * time.Second
	// The details of a managed instance are optional, so they may not hold up the message.
	instanceTimeout = 10 * time.Second
)

// noLog replaces the SDK's logger. With OCI_GO_SDK_DEBUG=v, which the SDK's error messages
// suggest, that one writes whole responses, and those contain the secrets
// (https://github.com/oracle/oci-go-sdk/blob/v65.134.1/common/log.go).
type noLog struct{}

func (noLog) LogLevel() int { return 0 }

func (noLog) Log(int, string, ...any) error { return nil }

func init() { common.SetSDKLogger(noLog{}) }

// Client calls OCI with one identity.
type Client struct {
	vaultID   string
	secrets   secrets.SecretsClient
	instances osmanagementhub.ManagedInstanceClient
}

// New returns a Client that reads secrets from one vault. The transport is
// http.DefaultTransport when nil. The Client repeats requests until the deadline of their
// context, which must have one, and logs a warning for each failed attempt.
func New(identity common.ConfigurationProvider, vaultID string, transport http.RoundTripper, log *slog.Logger) (*Client, error) {
	c := &Client{vaultID: vaultID}
	var err error
	if c.secrets, err = secrets.NewSecretsClientWithConfigurationProvider(identity); err != nil {
		return nil, fmt.Errorf("create the secrets client: %w", err)
	}
	if c.instances, err = osmanagementhub.NewManagedInstanceClientWithConfigurationProvider(identity); err != nil {
		return nil, fmt.Errorf("create the OS Management Hub client: %w", err)
	}
	// Like the SDK's default policy, this retries throttling and server errors with growing
	// pauses until the context's deadline. The default stops after eight attempts, does not
	// retry a refused connection, and replaces the last error with one about the deadline
	// (common/retry.go and common/errors.go in the SDK), so each error is logged here.
	retry := common.DefaultRetryPolicyWithoutEventualConsistency()
	retry.MaximumNumberAttempts = common.UnlimitedNumAttemptsValue
	retry.ShouldRetryOperation = func(r common.OCIOperationResponse) bool {
		if r.Error == nil {
			return false
		}
		_, answered := common.IsServiceError(r.Error)
		if answered && !common.IsErrorRetryableByDefault(r.Error) {
			return false
		}
		log.Warn("a request to OCI failed", "error", r.Error, "attempt", r.AttemptNumber)
		return true
	}
	for _, base := range []*common.BaseClient{&c.secrets.BaseClient, &c.instances.BaseClient} {
		base.HTTPClient = &http.Client{Timeout: requestTimeout, Transport: transport}
		base.SetCustomClientConfiguration(common.CustomClientConfiguration{RetryPolicy: &retry})
	}
	return c, nil
}

// Secret returns the current text of the named secret in the vault.
func (c *Client) Secret(ctx context.Context, name string) (string, error) {
	response, err := c.secrets.GetSecretBundleByName(ctx, secrets.GetSecretBundleByNameRequest{
		SecretName: &name,
		VaultId:    &c.vaultID,
		Stage:      secrets.GetSecretBundleByNameStageCurrent,
	})
	if err != nil {
		return "", fmt.Errorf("read secret %s: %w", name, err)
	}
	content, ok := response.SecretBundleContent.(secrets.Base64SecretBundleContentDetails)
	if !ok || content.Content == nil {
		return "", fmt.Errorf("secret %s has no base64 content", name)
	}
	value, err := base64.StdEncoding.DecodeString(*content.Content)
	if err != nil {
		return "", fmt.Errorf("secret %s is not valid base64", name)
	}
	if text := strings.TrimSpace(string(value)); text != "" {
		return text, nil
	}
	return "", fmt.Errorf("secret %s is empty", name)
}

// ManagedInstance describes an instance in OS Management Hub. It can return both an
// instance and an error, when only the examples of errata or packages could not be read.
func (c *Client) ManagedInstance(ctx context.Context, id string) (*event.ManagedInstance, error) {
	ctx, cancel := context.WithTimeout(ctx, instanceTimeout)
	defer cancel()
	found, err := c.instances.GetManagedInstance(ctx, osmanagementhub.GetManagedInstanceRequest{ManagedInstanceId: &id})
	if err != nil {
		return nil, fmt.Errorf("read managed instance: %w", err)
	}
	instance := &event.ManagedInstance{
		Name: value(found.DisplayName),
		OS:   strings.TrimSpace(value(found.OsName) + " " + value(found.OsVersion)),
		Updates: event.Updates{
			Total:       value(found.UpdatesAvailable),
			Security:    value(found.SecurityUpdatesAvailable),
			Bugfix:      value(found.BugUpdatesAvailable),
			Enhancement: value(found.EnhancementUpdatesAvailable),
			Other:       value(found.OtherUpdatesAvailable),
		},
		RebootRequired: value(found.IsRebootRequired),
	}

	var errataErr, packagesErr error
	var classes []osmanagementhub.ClassificationTypesEnum
	if instance.Updates.Security > 0 {
		classes = []osmanagementhub.ClassificationTypesEnum{osmanagementhub.ClassificationTypesSecurity}
		instance.SecurityErrata, errataErr = c.errata(ctx, id, classes)
	}
	if instance.Updates.Total > 0 {
		instance.Packages, packagesErr = c.packages(ctx, id, classes)
	}
	return instance, errors.Join(errataErr, packagesErr)
}

func (c *Client) errata(ctx context.Context, id string, classes []osmanagementhub.ClassificationTypesEnum) ([]string, error) {
	response, err := c.instances.ListManagedInstanceErrata(ctx, osmanagementhub.ListManagedInstanceErrataRequest{
		ManagedInstanceId:  &id,
		ClassificationType: classes,
		Limit:              new(2),
		SortBy:             osmanagementhub.ListManagedInstanceErrataSortByName,
	})
	if err != nil {
		return nil, fmt.Errorf("list errata: %w", err)
	}
	var names []string
	for _, erratum := range response.Items {
		names = appendName(names, erratum.Name)
	}
	return names, nil
}

func (c *Client) packages(ctx context.Context, id string, classes []osmanagementhub.ClassificationTypesEnum) ([]string, error) {
	response, err := c.instances.ListManagedInstanceUpdatablePackages(ctx, osmanagementhub.ListManagedInstanceUpdatablePackagesRequest{
		ManagedInstanceId:  &id,
		ClassificationType: classes,
		Limit:              new(3),
		SortBy:             osmanagementhub.ListManagedInstanceUpdatablePackagesSortByDisplayname,
	})
	if err != nil {
		return nil, fmt.Errorf("list updatable packages: %w", err)
	}
	var names []string
	for _, item := range response.Items {
		names = appendName(names, item.GetName())
	}
	return names, nil
}

func appendName(names []string, name *string) []string {
	if value(name) == "" {
		return names
	}
	return append(names, *name)
}

// value returns the zero value for an optional field that is missing.
func value[T any](field *T) T {
	if field == nil {
		var zero T
		return zero
	}
	return *field
}
