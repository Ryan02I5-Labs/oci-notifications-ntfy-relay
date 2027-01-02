package relay_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	_ "time/tzdata"

	"github.com/oracle/oci-go-sdk/v65/common"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/ociapi"
	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/relay"
)

var secretValues = map[string]string{
	"topic-name": "example-topic",
	"token-name": "example-token",
	"hcp-name":   "example-hcp-key",
}

// contractCase is one file of testdata/contract; its README.md describes the fields.
type contractCase struct {
	Why     string            `json:"why"`
	Env     map[string]string `json:"env"`
	Payload json.RawMessage   `json:"payload"`
	Body    *string           `json:"body"`
	Gateway *struct {
		Headers map[string]string `json:"headers"`
	} `json:"gateway"`
	OSMH   []exchange `json:"osmh"`
	Ntfy   []exchange `json:"ntfy"`
	Result string     `json:"result"`
}

type exchange struct {
	Call  string            `json:"call"`
	Query map[string]string `json:"query"`
	JSON  any               `json:"json"`
	Reply reply             `json:"reply"`
}

type reply struct {
	Status   int               `json:"status"`
	JSON     json.RawMessage   `json:"json"`
	Messages []json.RawMessage `json:"messages"`
}

func TestContract(t *testing.T) {
	paths, err := filepath.Glob("../../testdata/contract/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no contract cases found: %v", err)
	}
	identity := newIdentity(t)
	for _, path := range paths {
		t.Run(strings.TrimSuffix(filepath.Base(path), ".json"), func(t *testing.T) {
			content, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			decoder := json.NewDecoder(bytes.NewReader(content))
			decoder.DisallowUnknownFields()
			var c contractCase
			if err := decoder.Decode(&c); err != nil {
				t.Fatal(err)
			}
			if (c.Payload == nil) == (c.Body == nil) {
				t.Fatal("a case has either payload or body")
			}
			// The function has a deadline, and without one the relay does not retry.
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
				defer cancel()
				c.run(ctx, t, identity)
			})
		})
	}
}

func (c contractCase) run(ctx context.Context, t *testing.T, identity common.ConfigurationProvider) {
	zone, err := time.LoadLocation(c.Env["TZ"])
	if err != nil {
		t.Fatal(err)
	}
	formatter, known := event.NewFormatter(c.Env["NTFY_LANGUAGE"], zone)
	if !known {
		t.Fatalf("unknown language %q", c.Env["NTFY_LANGUAGE"])
	}
	network := &network{t: t, osmh: c.OSMH, ntfy: c.Ntfy}
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	oci, err := ociapi.New(identity, "example-vault", network, log)
	if err != nil {
		t.Fatal(err)
	}
	r := &relay.Relay{
		OCI: oci, Formatter: formatter, NtfyHost: "ntfy.example.com",
		TopicSecret: "topic-name", TokenSecret: "token-name", HCPKeySecret: "hcp-name",
		Transport: network, Log: log,
	}

	body := []byte(c.Payload)
	if c.Body != nil {
		body = []byte(*c.Body)
	}
	if c.Gateway == nil {
		err = r.FromOCI(ctx, body)
	} else {
		headers := http.Header{}
		for name, value := range c.Gateway.Headers {
			headers.Add(name, value)
		}
		err = r.FromHCP(ctx, body, headers.Values(relay.SignatureHeader))
	}

	result := "ok"
	if errors.Is(err, relay.ErrUnauthorized) {
		result = "unauthorized"
	} else if err != nil {
		result = "failed"
	}
	if result != c.Result {
		t.Errorf("got result %s (%v), want %s", result, err, c.Result)
	}
	if len(network.osmh) > 0 || len(network.ntfy) > 0 {
		t.Errorf("calls that were not made: %+v %+v", network.osmh, network.ntfy)
	}
	for _, value := range secretValues {
		if strings.Contains(logs.String(), value) || err != nil && strings.Contains(err.Error(), value) {
			t.Errorf("%s is in the logs or the error", value)
		}
	}
}

// network stands in for everything below net/http: it answers the calls that a case lists,
// in their order, and fails the test for any other call.
type network struct {
	t          *testing.T
	osmh, ntfy []exchange
}

func (n *network) RoundTrip(request *http.Request) (*http.Response, error) {
	service, _, _ := strings.Cut(request.URL.Host, ".")
	switch service {
	case "secrets":
		return n.secret(request)
	case "osmh":
		if !strings.HasPrefix(request.Header.Get("Authorization"), "Signature ") {
			n.t.Error("a request to OCI is not signed")
		}
		return n.answer(&n.osmh, request, "/20220901")
	default:
		if request.URL.Scheme+"://"+request.URL.Host != "https://ntfy.example.com" || request.Header.Get("Authorization") != "Bearer example-token" {
			n.t.Errorf("unexpected host or credentials: %s", request.URL)
		}
		return n.answer(&n.ntfy, request, "")
	}
}

func (n *network) answer(expected *[]exchange, request *http.Request, prefix string) (*http.Response, error) {
	got := exchange{Call: request.Method + " " + strings.TrimPrefix(request.URL.Path, prefix)}
	for name, values := range request.URL.Query() {
		if got.Query == nil {
			got.Query = map[string]string{}
		}
		got.Query[name] = strings.Join(values, ",")
	}
	if request.Body != nil {
		content, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if len(content) > 0 {
			if err := json.Unmarshal(content, &got.JSON); err != nil {
				return nil, err
			}
		}
	}
	if len(*expected) == 0 {
		n.t.Errorf("unexpected call: %+v", got)
		return respond(request, http.StatusInternalServerError, nil), nil
	}
	want := (*expected)[0]
	*expected = (*expected)[1:]
	got.Reply = want.Reply
	// The relay adds a random sequence ID to a message that has none, for its retries. A case
	// cannot list it, so it must be there and is then left out of the comparison.
	sent, _ := got.JSON.(map[string]any)
	if listed, ok := want.JSON.(map[string]any); ok && listed["sequence_id"] == nil {
		if id, _ := sent["sequence_id"].(string); len(id) != 26 {
			n.t.Errorf("the message has no random sequence ID: %q", id)
		}
		delete(sent, "sequence_id")
	}
	if !reflect.DeepEqual(got, want) {
		n.t.Errorf("call\n got %+v\nwant %+v", got, want)
	}
	lines := want.Reply.Messages
	if want.Reply.JSON != nil {
		lines = []json.RawMessage{want.Reply.JSON}
	}
	var body [][]byte
	for _, line := range lines {
		var compact bytes.Buffer
		if err := json.Compact(&compact, line); err != nil {
			return nil, err
		}
		body = append(body, compact.Bytes())
	}
	if request.Method == http.MethodPost && want.Reply.Status == http.StatusOK && len(body) == 0 {
		body = [][]byte{[]byte(`{"id":"example","event":"message"}`)}
	}
	return respond(request, want.Reply.Status, bytes.Join(body, []byte("\n"))), nil
}

func (n *network) secret(request *http.Request) (*http.Response, error) {
	query := request.URL.Query()
	value, ok := secretValues[query.Get("secretName")]
	if !ok || query.Get("vaultId") != "example-vault" || query.Get("stage") != "CURRENT" {
		n.t.Errorf("unexpected secret: %s", request.URL)
	}
	body, err := json.Marshal(map[string]any{
		"secretId": "example-secret", "versionNumber": 1,
		"secretBundleContent": map[string]string{"contentType": "BASE64", "content": base64.StdEncoding.EncodeToString([]byte(value + "\n"))},
	})
	return respond(request, http.StatusOK, body), err
}

func respond(request *http.Request, status int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: status, Request: request, Body: io.NopCloser(bytes.NewReader(body)),
		Header: http.Header{"Content-Type": {"application/json"}},
	}
}

// newIdentity returns an OCI identity with a new key, so that the SDK signs its requests.
func newIdentity(t *testing.T) common.ConfigurationProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return common.NewRawConfigurationProvider("example-tenancy", "example-user", "ap-osaka-1", "example-fingerprint", string(block), nil)
}

func TestHCPNeedsExactlyOneSignature(t *testing.T) {
	r := &relay.Relay{HCPKeySecret: "hcp-name"}
	// Without an OCI client, a call to Vault would panic.
	for _, signatures := range [][]string{nil, slices.Repeat([]string{strings.Repeat("00", 64)}, 2), {""}, {"x"}, {"00"}, {strings.Repeat("00", 65)}} {
		if err := r.FromHCP(t.Context(), []byte("{}"), signatures); !errors.Is(err, relay.ErrUnauthorized) {
			t.Errorf("%q: got %v", signatures, err)
		}
	}
}
