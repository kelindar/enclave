package execwire

import (
	"io"
	"sync"
	"sync/atomic"

	"github.com/gorilla/websocket"
	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Terminal handles the I/O shared by provider PTYs. The adapters
// supply the provider-specific message decoding and input encoding.
type Terminal struct {
	conn       *websocket.Conn
	next       func() (io.Reader, *int, error)
	send       func([]byte) error
	resizeOp   string
	frameLimit int
	pending    io.Reader
	read       sync.Mutex
	write      sync.Mutex
	exit       atomic.Pointer[int]
}

func NewTerminal(conn *websocket.Conn, next func() (io.Reader, *int, error), send func([]byte) error, resizeOp string, frameLimit int) *Terminal {
	return &Terminal{conn: conn, next: next, send: send, resizeOp: resizeOp, frameLimit: frameLimit}
}

// AsTerminal keeps a failed typed constructor from returning a non-nil interface.
func AsTerminal[T sandbox.Terminal](terminal T, err error) (sandbox.Terminal, error) {
	if err != nil {
		return nil, err
	}
	return terminal, nil
}

func (t *Terminal) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.read.Lock()
	defer t.read.Unlock()
	if t.exit.Load() != nil {
		return 0, io.EOF
	}
	for {
		if t.pending == nil {
			reader, exit, err := t.next()
			if err != nil {
				return 0, err
			}
			if exit != nil {
				t.exit.Store(exit)
				return 0, io.EOF
			}
			t.pending = reader
		}
		n, err := t.pending.Read(p)
		if err != io.EOF {
			return n, err
		}
		t.pending = nil
		if n != 0 {
			return n, nil
		}
	}
}

func (t *Terminal) Write(p []byte) (int, error) {
	t.write.Lock()
	defer t.write.Unlock()
	return writeChunks(p, t.frameLimit, t.send)
}

func (t *Terminal) Resize(cols, rows uint16) error {
	if cols == 0 || rows == 0 {
		return &sandbox.Error{Op: t.resizeOp, Kind: sandbox.ErrInvalid, Outcome: sandbox.NotDispatched}
	}
	t.write.Lock()
	defer t.write.Unlock()
	return t.conn.WriteJSON(struct {
		Type string `json:"type"`
		Cols uint16 `json:"cols"`
		Rows uint16 `json:"rows"`
	}{"resize", cols, rows})
}

func (t *Terminal) ExitCode() (int, bool) {
	if code := t.exit.Load(); code != nil {
		return *code, true
	}
	return 0, false
}

func (t *Terminal) Close() error { return t.conn.Close() }
