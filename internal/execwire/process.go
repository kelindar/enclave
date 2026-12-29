package execwire

import (
	"context"
	"io"
	"sync"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Process adapts a framed command connection to independent standard streams.
// Pipes apply backpressure without buffering the entire command output.
type Process struct {
	input          *processInput
	stdout, stderr *io.PipeReader
	done           chan struct{}
	closeOnce      sync.Once
	closeWire      func() error
	closeErr       error
	result         sandbox.Result
	err            error
}

func NewProcess(ctx context.Context, closeWire func() error, send func([]byte) error, eof func() error, receive func(io.Writer, io.Writer) (sandbox.Result, error)) *Process {
	stdout, stdoutWriter := io.Pipe()
	stderr, stderrWriter := io.Pipe()
	p := &Process{
		input: &processInput{send: send, eof: eof}, stdout: stdout, stderr: stderr,
		done: make(chan struct{}), closeWire: closeWire,
	}
	stop := context.AfterFunc(ctx, func() { _ = p.Close() })
	go func() {
		defer close(p.done)
		defer stop()
		p.result, p.err = receive(stdoutWriter, stderrWriter)
		_ = stdoutWriter.CloseWithError(p.err)
		_ = stderrWriter.CloseWithError(p.err)
		p.closeConnection()
	}()
	return p
}

func (p *Process) Stdin() io.WriteCloser { return p.input }
func (p *Process) Stdout() io.Reader     { return p.stdout }
func (p *Process) Stderr() io.Reader     { return p.stderr }
func (p *Process) Wait() (sandbox.Result, error) {
	<-p.done
	return p.result, p.err
}

func (p *Process) closeConnection() error {
	p.closeOnce.Do(func() { p.closeErr = p.closeWire() })
	return p.closeErr
}

func (p *Process) Close() error {
	_ = p.stdout.Close()
	_ = p.stderr.Close()
	return p.closeConnection()
}

type processInput struct {
	mu     sync.Mutex
	closed bool
	send   func([]byte) error
	eof    func() error
}

func (in *processInput) Write(data []byte) (int, error) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed {
		return 0, io.ErrClosedPipe
	}
	return writeChunks(data, 64<<10, in.send)
}

func writeChunks(data []byte, limit int, send func([]byte) error) (int, error) {
	written := 0
	for len(data) > 0 {
		n := min(len(data), limit)
		if err := send(data[:n]); err != nil {
			return written, err
		}
		written += n
		data = data[n:]
	}
	return written, nil
}

func (in *processInput) Close() error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.closed {
		return nil
	}
	in.closed = true
	return in.eof()
}
