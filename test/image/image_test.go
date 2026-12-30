//go:build image

// Package image tests the function's image from the outside. It calls the container as OCI
// Functions does (https://github.com/fnproject/docs/blob/master/fn/develop/fn-format.md) and lets
// it publish to a real ntfy server. In between is a TLS proxy that can make ntfy fail. The proxy
// also stands in for OCI Vault.
//
// It needs Linux, where the host itself has the address of Docker's default bridge, the images
// go-function and ntfy-server, and port 443 on that address. CONTRIBUTING.md has the commands.
// The environment variable VERSION names the version that go-function was built with, if any.
//
// The tests do not cover:
//   - the signature of a request to OCI: the vault here only looks for the function's identity in it;
//   - the CA certificates in the image, because SSL_CERT_FILE replaces them; CI only checks that
//     the file is there;
//   - a container that is paused between two calls and then resumed;
//   - API Gateway itself, whose headers the tests set, and the queries to OS Management Hub.
package image

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	vaultHost = "secrets.vaults.ap-osaka-1.oci.oraclecloud.com"
	ntfyHost  = "ntfy.example.com"

	// The topic and the key are those of the contract cases.
	topic  = "example-topic"
	hcpKey = "example-hcp-key"
	// ntfy accepts only tokens of this form (allowedTokenRegex in
	// https://github.com/binwiederhier/ntfy/blob/v2.40.0/user/util.go).
	token      = "tk_exampleexampleexampleexample1"
	wrongToken = "tk_exampleexampleexampleexample2"
	// passwordHash is the example of ntfy's documentation. Nothing signs in with a password.
	passwordHash = "$2a$10$YLiO8U21sX1uhZamTLJXHuxgVC0Z/GKISibrKCLohPgtG7yIxSk4C"

	// timeout is the timeout of the function in func.yaml.
	timeout = 30 * time.Second
	// shortTimeout leaves time for one or two attempts to publish.
	shortTimeout = 10 * time.Second
)

// reaction is what the proxy does with a request to publish.
type reaction int

const (
	forward     reaction = iota
	unavailable          // Answer 503 without asking ntfy.
	// disconnect lets ntfy accept the message and then aborts the answer. In HTTP/2 this resets only
	// the stream of the request; in HTTP/1.1 it closes the connection
	// (https://pkg.go.dev/net/http#ErrAbortHandler).
	disconnect
)

// The protocols between the function and the proxy, as in http.Request.Proto.
const (
	http1 = "HTTP/1.1"
	http2 = "HTTP/2.0"
)

// bench is a running function with the services that it uses.
type bench struct {
	t         *testing.T
	protocol  string
	token     string                     // What the vault has as the ntfy token.
	react     func(attempt int) reaction // Nil means that ntfy works.
	identity  string                     // The function's resource principal token.
	ntfy      *url.URL
	proxy     http.Handler
	container string
	client    *http.Client
	attempts  atomic.Int32 // Requests to publish.
	down      atomic.Bool  // Every request to ntfy fails, also a search.
}

// start runs the function behind a proxy that speaks HTTP/2.
func start(t *testing.T, token string, react func(attempt int) reaction) *bench {
	t.Helper()
	return startWith(t, http2, token, react)
}

// startWith runs the function. All that it uses is new, so a test finds only its own messages.
func startWith(t *testing.T, protocol, token string, react func(attempt int) reaction) *bench {
	t.Helper()
	b := &bench{t: t, protocol: protocol, token: token, react: react}
	b.startNtfy()

	identity := t.TempDir()
	b.startProxy(identity)

	sockets := t.TempDir()
	// The function's user in the container differs from the one that runs the test.
	if err := os.Chmod(sockets, 0o777); err != nil {
		t.Fatal(err)
	}
	b.container = b.run("go-function", nil,
		// The limits of OCI Functions, and the memory in func.yaml.
		"--read-only", "--tmpfs", "/tmp", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--memory", "128m", "--memory-swap", "128m",
		"--add-host", vaultHost+":host-gateway", "--add-host", ntfyHost+":host-gateway",
		"--volume", identity+":/identity:ro", "--volume", sockets+":/iofs",
		"--env", "FN_FORMAT=http-stream", "--env", "FN_LISTENER=unix:/iofs/fn.sock",
		// crypto/x509 reads this one (https://pkg.go.dev/crypto/x509#SystemCertPool).
		"--env", "SSL_CERT_FILE=/identity/ca.pem",
		// The SDK's resource principal, as files
		// (https://github.com/oracle/oci-go-sdk/blob/v65.134.1/common/auth/resource_principal_key_provider.go).
		"--env", "OCI_RESOURCE_PRINCIPAL_VERSION=2.2", "--env", "OCI_RESOURCE_PRINCIPAL_REGION=ap-osaka-1",
		"--env", "OCI_RESOURCE_PRINCIPAL_RPST=/identity/rpst",
		"--env", "OCI_RESOURCE_PRINCIPAL_PRIVATE_PEM=/identity/key.pem",
		"--env", "OCI_VAULT_ID=example-vault", "--env", "NTFY_HOST="+ntfyHost,
		"--env", "NTFY_TOPIC_SECRET_NAME=topic-name", "--env", "NTFY_TOKEN_SECRET_NAME=token-name",
		"--env", "HCP_TERRAFORM_NOTIFICATION_SECRET_NAME=hcp-name",
		"--env", "NTFY_LANGUAGE=en", "--env", "TZ=UTC",
		// Makes OCI's SDK log its responses, which contain the secrets, unless the relay prevents it.
		"--env", "OCI_GO_SDK_DEBUG=v",
	)
	t.Cleanup(func() {
		_, logs, err := docker("logs", b.container)
		if err != nil {
			t.Errorf("read the function's logs: %v", err)
		}
		// The SDK writes this to the same place as its responses, before the relay can prevent it.
		if !strings.Contains(logs, "logger level set to") {
			t.Error("the SDK's debug log was not on, so this test proves nothing about it")
		}
		for _, secret := range []string{topic, b.token, hcpKey} {
			if strings.Contains(logs, secret) || strings.Contains(logs, base64.StdEncoding.EncodeToString([]byte(secret))) {
				t.Errorf("the function logged %s", secret)
			}
		}
		if state, errs, _ := docker("inspect", "--format", "running={{.State.Running}} oom={{.State.OOMKilled}}", b.container); state != "running=true oom=false" {
			t.Errorf("the function did not survive the test: %s %s", state, errs)
		}
	})

	socket := filepath.Join(sockets, "fn.sock")
	b.client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}
	// Fn waits for the socket for 5 seconds.
	b.wait(5*time.Second, "the function's socket", func() bool {
		_, err := os.Stat(socket)
		return err == nil
	})
	return b
}

// startNtfy runs a server on which only the token gives access to the topic
// (https://docs.ntfy.sh/config/#access-control). It accepts attachments, because ntfy turns a
// message that is too long into one.
func (b *bench) startNtfy() {
	b.t.Helper()
	container := b.run("ntfy-server", []string{"serve"},
		"--publish", "127.0.0.1::80",
		"--env", "NTFY_BASE_URL=https://"+ntfyHost, "--env", "NTFY_ATTACHMENT_CACHE_DIR=/tmp/attachments",
		"--env", "NTFY_AUTH_FILE=/tmp/user.db", "--env", "NTFY_AUTH_DEFAULT_ACCESS=deny-all",
		"--env", "NTFY_AUTH_USERS=relay:"+passwordHash+":user",
		"--env", "NTFY_AUTH_ACCESS=relay:"+topic+":rw", "--env", "NTFY_AUTH_TOKENS=relay:"+token,
	)
	address, _ := b.docker("port", container, "80/tcp")
	b.ntfy = &url.URL{Scheme: "http", Host: address}
	b.wait(30*time.Second, "ntfy", func() bool {
		response, err := http.Get(b.ntfy.JoinPath("v1/health").String())
		if err != nil {
			return false
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
}

// startProxy serves the two hosts that the function calls. It writes the certificate and the
// function's identity to the folder.
func (b *bench) startProxy(folder string) {
	b.t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		b.t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{vaultHost, ntfyHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true, IsCA: true,
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		b.t.Fatal(err)
	}
	// The SDK reads the tenancy and the expiry from the token; only OCI checks its signature.
	encode := base64.RawURLEncoding.EncodeToString
	claims := fmt.Sprintf(`{"res_tenant":"example-tenancy","exp":%d}`, time.Now().Add(time.Hour).Unix())
	b.identity = encode([]byte(`{"alg":"RS256"}`)) + "." + encode([]byte(claims)) + "." + encode([]byte("example"))
	for name, content := range map[string][]byte{
		"ca.pem":  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}),
		"key.pem": pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}),
		"rpst":    []byte(b.identity),
	} {
		if err := os.WriteFile(filepath.Join(folder, name), content, 0o644); err != nil {
			b.t.Fatal(err)
		}
	}

	b.proxy = httputil.NewSingleHostReverseProxy(b.ntfy)
	// The relay always calls OCI Vault on the default port. The container reaches the host at the
	// address of Docker's default bridge
	// (https://docs.docker.com/reference/cli/docker/container/run/#add-host). Some of GitHub's Arm
	// runners have a proxy of their own on 127.0.0.2:443, so this does not listen on all addresses.
	address, _ := b.docker("network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", "bridge")
	if address == "" {
		b.t.Fatal("Docker's default bridge has no address")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(address, "443"))
	if err != nil {
		b.t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(b)
	_ = server.Listener.Close()
	server.Listener = listener
	server.EnableHTTP2 = b.protocol == http2
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{certificate}, PrivateKey: key}}}
	server.StartTLS()
	b.t.Cleanup(server.Close)
}

func (b *bench) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Host {
	case vaultHost:
		b.secret(w, r)
		return
	case ntfyHost:
	default:
		b.t.Errorf("unexpected host %s", r.Host)
		return
	}
	if r.Proto != b.protocol {
		b.t.Errorf("the function used %s", r.Proto)
	}
	next := forward
	if r.Method == http.MethodPost {
		attempt := int(b.attempts.Add(1))
		if b.react != nil {
			next = b.react(attempt)
		}
	}
	if b.down.Load() {
		next = unavailable
	}
	switch next {
	case forward:
		b.proxy.ServeHTTP(w, r)
	case unavailable:
		w.WriteHeader(http.StatusServiceUnavailable)
	case disconnect:
		answer := httptest.NewRecorder()
		b.proxy.ServeHTTP(answer, r)
		if answer.Code != http.StatusOK {
			b.t.Errorf("ntfy answered %d", answer.Code)
		}
		panic(http.ErrAbortHandler)
	}
}

// secret answers as OCI Vault does
// (https://docs.oracle.com/en-us/iaas/api/#/en/secretretrieval/20190301/SecretBundle/GetSecretBundleByName).
func (b *bench) secret(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	value, ok := map[string]string{"topic-name": topic, "token-name": b.token, "hcp-name": hcpKey}[query.Get("secretName")]
	if !ok || r.URL.Path != "/20190301/secretbundles/actions/getByName" || query.Get("vaultId") != "example-vault" {
		b.t.Errorf("unexpected request to OCI: %s", r.URL)
	}
	if !strings.Contains(r.Header.Get("Authorization"), `keyId="ST$`+b.identity+`"`) {
		b.t.Error("a request to OCI is not signed with the function's identity")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"secretId": "example-secret", "versionNumber": 1,
		"secretBundleContent": map[string]string{"contentType": "BASE64", "content": base64.StdEncoding.EncodeToString([]byte(value))},
	})
}

// run starts a container and removes it after the test. A missing image is an error.
func (b *bench) run(image string, command []string, options ...string) string {
	b.t.Helper()
	arguments := append([]string{"run", "--detach", "--pull", "never"}, options...)
	arguments = append(append(arguments, image), command...)
	container, _ := b.docker(arguments...)
	b.t.Cleanup(func() {
		// Nothing here may end the cleanup before the container is removed.
		if b.t.Failed() {
			out, errs, err := docker("logs", container)
			b.t.Logf("logs of %s (error: %v):\n%s\n%s", image, err, out, errs)
		}
		if _, errs, err := docker("rm", "--force", "--volumes", container); err != nil {
			b.t.Errorf("remove the container of %s: %v\n%s", image, err, errs)
		}
	})
	return container
}

// docker runs a command that has to succeed.
func (b *bench) docker(arguments ...string) (stdout, stderr string) {
	b.t.Helper()
	stdout, stderr, err := docker(arguments...)
	if err != nil {
		b.t.Fatalf("docker %s: %v\n%s", arguments[0], err, stderr)
	}
	return stdout, stderr
}

func docker(arguments ...string) (stdout, stderr string, err error) {
	// Cleanups call this too, when the context of the test has ended.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var out, errs bytes.Buffer
	command := exec.CommandContext(ctx, "docker", arguments...)
	command.Stdout, command.Stderr = &out, &errs
	err = command.Run()
	return strings.TrimSpace(out.String()), errs.String(), err
}

func (b *bench) wait(limit time.Duration, what string, ready func() bool) {
	b.t.Helper()
	for end := time.Now().Add(limit); !ready(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			b.t.Fatalf("waited %v for %s", limit, what)
		}
	}
}

// call invokes the function and returns its response. As in Fn, a call ends at its deadline.
func (b *bench) call(body string, limit time.Duration, headers http.Header) (string, http.Header, error) {
	b.t.Helper()
	deadline := time.Now().Add(limit)
	ctx, cancel := context.WithDeadline(b.t.Context(), deadline)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost:8080/call", strings.NewReader(body))
	if err != nil {
		b.t.Fatal(err)
	}
	maps.Copy(request.Header, headers)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Fn-Call-Id", "example-call")
	request.Header.Set("Fn-Deadline", deadline.UTC().Format(time.RFC3339))
	response, err := b.client.Do(request)
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	return strings.TrimSpace(string(content)), response.Header, err
}

// succeeds invokes the function and expects its answer to a message that ntfy has.
func (b *bench) succeeds(body string, headers http.Header) http.Header {
	b.t.Helper()
	answer, received, err := b.call(body, timeout, headers)
	if err != nil || answer != `{"ok":true}` {
		b.t.Fatalf("got %q, %v", answer, err)
	}
	return received
}

// fails invokes the function and expects that it closes the connection before the deadline, which
// is what makes an invocation fail, and that it logs the reason.
func (b *bench) fails(body string, headers http.Header, reason string) {
	b.t.Helper()
	answer, _, err := b.call(body, shortTimeout, headers)
	if !errors.Is(err, io.EOF) {
		b.t.Errorf("got %q, %v; want a closed connection", answer, err)
	}
	b.logged("ntfy-relay handler error", reason)
}

// logged expects one log entry with all of the texts. Docker can have an entry a little later than
// the test has the response.
func (b *bench) logged(texts ...string) {
	b.t.Helper()
	b.wait(5*time.Second, fmt.Sprintf("a log entry with %q", texts), func() bool {
		_, logs := b.docker("logs", b.container)
		for entry := range strings.Lines(logs) {
			if !slices.ContainsFunc(texts, func(text string) bool { return !strings.Contains(entry, text) }) {
				return true
			}
		}
		return false
	})
}

// message holds the fields that the relay sets, and the one that it must not cause.
type message struct {
	Title      string          `json:"title"`
	Message    string          `json:"message"`
	Tags       []string        `json:"tags"`
	Priority   int             `json:"priority"`
	Click      string          `json:"click"`
	SequenceID string          `json:"sequence_id"`
	Attachment json.RawMessage `json:"attachment"`
}

// messages reads the topic from ntfy itself (https://docs.ntfy.sh/subscribe/api/#poll-for-messages)
// and expects a number of messages.
func (b *bench) messages(count int) []message {
	b.t.Helper()
	request, err := http.NewRequestWithContext(b.t.Context(), http.MethodGet, b.ntfy.JoinPath(topic, "json").String()+"?poll=1&since=all", nil)
	if err != nil {
		b.t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		b.t.Fatalf("ntfy answered %s", response.Status)
	}
	var found []message
	for lines := json.NewDecoder(response.Body); ; {
		var next message
		if err := lines.Decode(&next); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			b.t.Fatal(err)
		}
		found = append(found, next)
	}
	if len(found) != count {
		b.t.Fatalf("ntfy has %d messages, want %d: %+v", len(found), count, found)
	}
	return found
}

// contractCase reads a request, and the message that it leads to, from testdata/contract.
func contractCase(t *testing.T, name string) (body string, headers http.Header, want message) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("../../testdata/contract", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Payload json.RawMessage                      `json:"payload"`
		Body    string                               `json:"body"`
		Gateway *struct{ Headers map[string]string } `json:"gateway"`
		Ntfy    []struct{ JSON message }             `json:"ntfy"`
	}
	if err := json.Unmarshal(content, &c); err != nil {
		t.Fatal(err)
	}
	if c.Body == "" {
		c.Body = string(c.Payload)
	}
	headers = http.Header{}
	if c.Gateway != nil {
		// The HTTP gateway extension in Fn's container contract.
		headers.Set("Fn-Intent", "httprequest")
		headers.Set("Fn-Http-Method", http.MethodPost)
		headers.Set("Fn-Http-Request-Url", "/example")
		for name, value := range c.Gateway.Headers {
			headers.Set("Fn-Http-H-"+name, value)
		}
	}
	return c.Body, headers, c.Ntfy[len(c.Ntfy)-1].JSON
}

func compare(t *testing.T, got, want message) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("message\n got %+v\nwant %+v", got, want)
	}
}

func TestDelivery(t *testing.T) {
	b := start(t, token, nil)
	body, headers, want := contractCase(t, "oci-alarm-firing")
	b.succeeds(body, headers)
	compare(t, b.messages(1)[0], want)

	// OCI Notifications can deliver a message more than once.
	b.succeeds(body, headers)
	b.logged("skipped redelivered notification", `"version":"`+cmp.Or(os.Getenv("VERSION"), "dev")+`"`)
	b.messages(1)
	if got := b.attempts.Load(); got != 1 {
		t.Errorf("published %d times", got)
	}
}

func TestNtfyRecovers(t *testing.T) {
	b := start(t, token, func(attempt int) reaction {
		if attempt == 1 {
			return unavailable
		}
		return forward
	})
	body, headers, want := contractCase(t, "oci-alarm-firing")
	b.succeeds(body, headers)
	compare(t, b.messages(1)[0], want)
	if got := b.attempts.Load(); got != 2 {
		t.Errorf("published %d times", got)
	}
}

func TestNtfyStaysDown(t *testing.T) {
	for source, name := range map[string]string{"direct": "oci-alarm-firing", "gateway": "hcp-run-completed"} {
		t.Run(source, func(t *testing.T) {
			b := start(t, token, nil)
			b.down.Store(true)
			body, headers, _ := contractCase(t, name)
			b.fails(body, headers, "gave up retrying: ntfy answered 503")
			b.logged("could not check whether ntfy has the message", "ntfy answered 503")
			b.messages(0)
		})
	}
}

func TestAnswerIsLost(t *testing.T) {
	for name, protocol := range map[string]string{"stream reset": http2, "connection closed": http1} {
		t.Run(name, func(t *testing.T) {
			b := startWith(t, protocol, token, func(attempt int) reaction {
				if attempt == 1 {
					return disconnect
				}
				return forward
			})
			body, headers, want := contractCase(t, "oci-alarm-firing")
			b.succeeds(body, headers)
			compare(t, b.messages(1)[0], want)
		})
	}
}

func TestGateway(t *testing.T) {
	b := start(t, token, nil)
	body, headers, want := contractCase(t, "hcp-run-completed")
	if status := b.succeeds(body, headers).Get("Fn-Http-Status"); status != "200" {
		t.Errorf("the status for API Gateway is %q", status)
	}
	got := b.messages(1)[0]
	// The relay makes up an ID for a message that has none.
	if len(got.SequenceID) != 26 {
		t.Errorf("the message has no random sequence ID: %q", got.SequenceID)
	}
	want.SequenceID = got.SequenceID
	compare(t, got, want)
}

func TestWrongToken(t *testing.T) {
	b := start(t, wrongToken, nil)
	body, headers, _ := contractCase(t, "oci-alarm-firing")
	b.fails(body, headers, "ntfy answered 401")
	b.messages(0)
	if got := b.attempts.Load(); got != 1 {
		t.Errorf("published %d times", got)
	}
}

func TestLongestMessage(t *testing.T) {
	b := start(t, token, nil)
	// The first text reaches ntfy's limit for a message. The second doubles in JSON, which has a
	// limit too.
	for i, text := range []string{strings.Repeat("報", 3000), strings.Repeat(`"`, 5000)} {
		body, err := json.Marshal(map[string]any{
			"dedupeKey": fmt.Sprint("example-key-", i), "timestampEpochMillis": 1793354400000,
			"type": "OK_TO_FIRING", "severity": "CRITICAL", "title": "example", "body": text,
		})
		if err != nil {
			t.Fatal(err)
		}
		b.succeeds(string(body), nil)
		got := b.messages(i + 1)[i]
		if got.Attachment != nil {
			t.Errorf("message %d became an attachment", i)
		}
		if size := len(got.Message); size < 3500 || size > 4096 || !strings.HasPrefix(got.Message, text[:3000]) {
			t.Errorf("message %d has %d bytes: %.40q", i, size, got.Message)
		}
	}
}
