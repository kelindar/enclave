package conformance_test

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Local contract double. Two parallel Live cases get independent workspaces.
type workspaces struct {
	files, starting sync.Map
	stopped         bool
}

func (w *workspaces) Create(_ context.Context, opts sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	w.files.Store(opts.RequestID, []byte(nil))
	if w.stopped {
		w.starting.Store(opts.RequestID, true)
	}
	return sandbox.SandboxRef{Provider: "local", ID: opts.RequestID}, nil
}
func (w *workspaces) Status(_ context.Context, r sandbox.SandboxRef) (sandbox.Status, error) {
	if err := sandbox.ValidateRef(r, "local"); err != nil {
		return sandbox.Status{}, err
	}
	if _, ok := w.files.Load(r.ID); !ok {
		if w.stopped {
			return sandbox.Status{State: sandbox.Stopped}, nil
		}
		return sandbox.Status{}, sandbox.ErrNotFound
	}
	if _, first := w.starting.LoadAndDelete(r.ID); first {
		return sandbox.Status{State: sandbox.Pending}, nil
	}
	return sandbox.Status{State: sandbox.Running}, nil
}
func (w *workspaces) Delete(_ context.Context, r sandbox.SandboxRef) error {
	w.files.Delete(r.ID)
	return nil
}
func (w *workspaces) WriteFile(_ context.Context, r sandbox.SandboxRef, _ string, src io.Reader) error {
	data, err := io.ReadAll(src)
	if err == nil {
		w.files.Store(r.ID, data)
	}
	return err
}
func (w *workspaces) ReadFile(_ context.Context, r sandbox.SandboxRef, _ string, dst io.Writer) error {
	data, _ := w.files.Load(r.ID)
	payload, ok := data.([]byte)
	if !ok {
		return sandbox.ErrNotFound
	}
	_, err := dst.Write(payload)
	return err
}
func (*workspaces) Exec(_ context.Context, _ sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	if len(cmd.Argv) == 5 {
		return sandbox.Result{Stdout: []byte(cmd.Argv[4]), Stderr: []byte("err"), ExitCode: new(7)}, nil
	}
	return sandbox.Result{Stdout: bytes.Repeat([]byte("x"), 1<<20), Stderr: bytes.Repeat([]byte("y"), 1<<20), StdoutTruncated: true, StderrTruncated: true, ExitCode: new(0)}, nil
}

func TestContract(t *testing.T) {
	w := new(workspaces)
	ctx := t.Context()
	ref, err := w.Create(ctx, conformance.RecoveryOptions())
	require.NoError(t, err)
	conformance.CleanupSandbox(t, w, ref)
	conformance.WaitRunning(t, ctx, w, ref)
	t.Setenv("ENCLAVE_LIVE", "1")
	conformance.CleanupSandbox(t, nil, sandbox.SandboxRef{})
	t.Run("missing credentials", func(t *testing.T) {
		t.Setenv("FIXTURE_ONLY", "")
		conformance.RequireLive(t, "FIXTURE_ONLY")
		t.Fatal("should skip when credentials are missing")
	})
	t.Setenv("FIXTURE_ONLY", "test")
	conformance.RequireLive(t, "FIXTURE_ONLY")
	t.Run("pending to stopped", func(t *testing.T) { conformance.Live(t, &workspaces{stopped: true}, conformance.RecoveryOptions) })
	t.Run("parallel workspaces", func(t *testing.T) { conformance.Live(t, w, conformance.RecoveryOptions) })
}

type duplex struct {
	input                       bytes.Buffer
	tail, diag                  io.Reader
	out, diagnostic             string
	code                        *int
	writeErr, closeErr, waitErr error
}

func (p *duplex) Stdin() io.WriteCloser { return p }
func (p *duplex) Close() error          { return p.closeErr }
func (p *duplex) Write(data []byte) (int, error) {
	if p.writeErr != nil {
		return 0, p.writeErr
	}
	return p.input.Write(data)
}
func (p *duplex) Stdout() io.Reader             { return io.MultiReader(strings.NewReader(p.out), p.tail) }
func (p *duplex) Stderr() io.Reader             { return io.MultiReader(strings.NewReader(p.diagnostic), p.diag) }
func (p *duplex) Wait() (sandbox.Result, error) { return sandbox.Result{ExitCode: p.code}, p.waitErr }
func (p *duplex) OpenProcess(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Process, error) {
	return p, nil
}

func newDuplex() *duplex {
	return &duplex{tail: strings.NewReader(""), diag: strings.NewReader(""), out: "first\nsecond\n", diagnostic: "diagnostic\ndiagnostic\n", code: new(7)}
}

func TestDuplex(t *testing.T) {
	ref := sandbox.SandboxRef{ID: "sample"}
	p := newDuplex()
	conformance.Process(t, p, ref)
	assert.Equal(t, p.out, p.input.String())
	require.NoError(t, demo.CheckProcess(t.Context(), newDuplex(), ref))
	p.waitErr = io.ErrUnexpectedEOF
	require.ErrorIs(t, demo.CheckProcess(t.Context(), p, ref), io.ErrUnexpectedEOF)
	for name, mutate := range map[string]func(*duplex){
		"write":        func(p *duplex) { p.writeErr = io.ErrClosedPipe },
		"read":         func(p *duplex) { p.tail = iotest.ErrReader(io.ErrUnexpectedEOF) },
		"diagnostic":   func(p *duplex) { p.diag = iotest.ErrReader(io.ErrUnexpectedEOF) },
		"short":        func(p *duplex) { p.out = "first\n" },
		"wrong":        func(p *duplex) { p.out = "different\n" },
		"trailing":     func(p *duplex) { p.out += "more" },
		"stderr":       func(p *duplex) { p.diagnostic = "unexpected" },
		"missing exit": func(p *duplex) { p.code = nil },
		"bad exit":     func(p *duplex) { p.code = new(0) },
		"close":        func(p *duplex) { p.closeErr = io.ErrClosedPipe },
		"wait":         func(p *duplex) { p.waitErr = io.ErrUnexpectedEOF },
	} {
		t.Run(name, func(t *testing.T) { p := newDuplex(); mutate(p); assert.Error(t, conformance.CheckDuplex(p)) })
	}
}
