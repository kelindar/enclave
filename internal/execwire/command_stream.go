// Package execwire contains the shared command-output behavior.
package execwire

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Capture retains at most 1 MiB and discards excess output without interrupting
// the stream. Bytes remains valid until the next call to Write.
type Capture struct {
	buf       bytes.Buffer
	truncated bool
}

func (c *Capture) Write(p []byte) (int, error) {
	n := min(len(p), (1<<20)-c.buf.Len())
	c.buf.Write(p[:n])
	c.truncated = c.truncated || n < len(p)
	return len(p), nil
}

func (c *Capture) Bytes() []byte   { return c.buf.Bytes() }
func (c *Capture) Truncated() bool { return c.truncated }

type CapturedOutput struct {
	Stdout, Stderr Capture
}

func (output *CapturedOutput) Result(result sandbox.Result) sandbox.Result {
	result.Stdout, result.Stderr = output.Stdout.Bytes(), output.Stderr.Bytes()
	result.StdoutTruncated = result.StdoutTruncated || output.Stdout.Truncated()
	result.StderrTruncated = result.StderrTruncated || output.Stderr.Truncated()
	return result
}

func Collect(ctx context.Context, streamer sandbox.Streamer, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	var output CapturedOutput
	result, err := streamer.ExecStream(ctx, ref, cmd, &output.Stdout, &output.Stderr)
	return output.Result(result), err
}

func Write(dst io.Writer, data []byte) error {
	if dst == nil {
		return nil
	}
	n, err := dst.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func NDJSON(r io.Reader, limit int) func(any) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 4096), limit)
	return func(dst any) error {
		if scanner.Scan() {
			return json.Unmarshal(scanner.Bytes(), dst)
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		return io.EOF
	}
}

type Frame struct {
	Type   string
	Data   []byte
	Result sandbox.Result
	Ignore bool
}

// ReadResponse owns the HTTP response while reading its NDJSON execution frames.
func ReadResponse[T any](resp *http.Response, err error, limit int, frame func(T) (Frame, error), stdout, stderr io.Writer, failure func(bool, error) error) (sandbox.Result, error) {
	if err != nil {
		return sandbox.Result{}, err
	}
	defer resp.Body.Close()
	return Read(NDJSON(resp.Body, limit), frame, stdout, stderr, failure)
}

func Read[T any](next func(any) error, frame func(T) (Frame, error), stdout, stderr io.Writer, failure func(writing bool, cause error) error) (sandbox.Result, error) {
	var result sandbox.Result
	for {
		var event T
		if err := next(&event); err != nil {
			return result, failure(false, err)
		}
		f, err := frame(event)
		if err != nil {
			return result, err
		}
		if f.Ignore {
			result.StdoutTruncated = result.StdoutTruncated || f.Result.StdoutTruncated
			result.StderrTruncated = result.StderrTruncated || f.Result.StderrTruncated
			continue
		}
		switch f.Type {
		case "stdout", "stderr":
			dst := stdout
			if f.Type == "stderr" {
				dst = stderr
			}
			if err := Write(dst, f.Data); err != nil {
				return result, failure(true, err)
			}
		case "exit":
			if f.Result.ExitCode != nil {
				f.Result.StdoutTruncated = f.Result.StdoutTruncated || result.StdoutTruncated
				f.Result.StderrTruncated = f.Result.StderrTruncated || result.StderrTruncated
				return f.Result, nil
			}
			fallthrough
		default:
			return result, failure(false, nil)
		}
	}
}
