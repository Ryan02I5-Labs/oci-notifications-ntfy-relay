package ntfy

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// network connects a client to a server in memory, so that a test can run on synctest's clock.
type network struct {
	accept chan net.Conn
	closed chan struct{}
	once   sync.Once
	dialed []*wire
}

// wire is the client's end of a connection. Once cut, it swallows what the client sends, like a
// path that drops packets without an answer.
type wire struct {
	net.Conn
	cut atomic.Bool
}

func (w *wire) Write(data []byte) (int, error) {
	if w.cut.Load() {
		return len(data), nil
	}
	return w.Conn.Write(data)
}

func (n *network) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	n.accept <- server
	w := &wire{Conn: client}
	n.dialed = append(n.dialed, w)
	return w, nil
}

func (n *network) Accept() (net.Conn, error) {
	select {
	case conn := <-n.accept:
		return conn, nil
	case <-n.closed:
		return nil, net.ErrClosed
	}
}

func (n *network) Close() error   { n.once.Do(func() { close(n.closed) }); return nil }
func (n *network) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestPublishLeavesADeadConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := &network{accept: make(chan net.Conn), closed: make(chan struct{})}
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
			if request.ProtoMajor != 2 {
				t.Errorf("the client used %s; this test is about HTTP/2", request.Proto)
			}
			if request.Method == http.MethodPost {
				_, _ = io.WriteString(w, `{"id":"example","event":"message"}`)
			}
		}))
		_ = server.Listener.Close()
		server.Listener = n
		server.EnableHTTP2 = true
		server.StartTLS()
		defer server.Close()

		transport := defaultTransport.Clone()
		transport.Proxy = nil
		transport.DialContext = n.dial
		transport.TLSClientConfig = server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		defer transport.CloseIdleConnections()
		client := &Client{Host: "example.com", Topic: "example-topic", Token: "example-token", Transport: transport}

		ctx, cancel := context.WithTimeout(t.Context(), 28*time.Second)
		defer cancel()
		if _, err := client.Published(ctx, "id"); err != nil {
			t.Fatal(err)
		}
		n.dialed[0].cut.Store(true)
		if err := client.Publish(ctx, message, "id"); err != nil {
			t.Fatalf("the retry did not reach ntfy: %v", err)
		}
		if len(n.dialed) != 2 {
			t.Errorf("opened %d connections, want a second one after the first died", len(n.dialed))
		}
	})
}
