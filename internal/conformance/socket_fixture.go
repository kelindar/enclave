package conformance

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
)

// Socket serves WebSocket sessions on loopback. The callback borrows the
// connection until it returns. Cleanup waits for the hijacked sessions.
func Socket(t *testing.T, serve func(*websocket.Conn, *http.Request)) string {
	t.Helper()
	var sessions sync.WaitGroup
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions.Add(1)
		defer sessions.Done()
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer func() { assert.NoError(t, conn.Close()) }()
		deadline := time.Now().Add(5 * time.Second)
		assert.NoError(t, conn.SetReadDeadline(deadline))
		assert.NoError(t, conn.SetWriteDeadline(deadline))
		serve(conn, r)
	}))
	t.Cleanup(func() {
		server.Close()
		sessions.Wait()
	})
	return server.URL
}

// FailSocketWrite returns a loopback dialer that fails after n successful
// WebSocket writes. The initial HTTP upgrade always passes through.
func FailSocketWrite(n int) websocket.Dialer {
	return websocket.Dialer{NetDialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &brokenSocket{Conn: conn, remaining: n + 1}, nil
	}}
}

type brokenSocket struct {
	net.Conn
	remaining int
}

func (c *brokenSocket) Write(data []byte) (int, error) {
	if c.remaining == 0 {
		return 0, io.ErrClosedPipe
	}
	c.remaining--
	return c.Conn.Write(data)
}
