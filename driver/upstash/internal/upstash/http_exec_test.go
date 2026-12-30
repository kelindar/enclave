package upstash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	demo "github.com/kelindar/enclave/internal/demoenv"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/execwire"
)

// Only the native HTTP protocol tests use these endpoints. SDK execution uses WebSockets.
const (
	exitMarker  = "event: exit\n"
	errorMarker = "event: error\n"
	maxMarker   = len(errorMarker)
)

func (c *Client) ExecBuffered(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	target := execHTTPRoute(ref, cmd, "exec upstash box").Append("/exec")
	data, err := boxValue[execResponse](c, ctx, http.MethodPost, target, execHTTPBody(cmd))
	if err != nil {
		return sandbox.Result{}, err
	}
	var output execwire.CapturedOutput
	_, _ = output.Stdout.Write([]byte(data.Output))
	_, _ = output.Stderr.Write([]byte(data.Error))
	result := output.Result(sandbox.Result{ExitCode: data.ExitCode})
	if data.ExitCode == nil {
		return result, &sandbox.Error{Op: "exec upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown}
	}
	return result, nil
}
func (c *Client) ExecCombinedStream(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command, stdout, stderr io.Writer) (sandbox.Result, error) {
	const op = "stream upstash box"
	target := execHTTPRoute(ref, cmd, op).Append("/exec-stream")
	resp, err := c.requestJSON(ctx, http.MethodPost, target, execHTTPBody(cmd), op)
	if err != nil {
		return sandbox.Result{}, err
	}
	defer resp.Body.Close()
	var capture execwire.CapturedOutput
	var output io.Writer = &capture.Stdout
	if stdout != nil {
		output = io.MultiWriter(stdout, output)
	}
	exit, err := consumeStream(resp.Body, output)
	return capture.Result(sandbox.Result{ExitCode: exit}), err
}
func execHTTPRoute(ref sandbox.SandboxRef, cmd sandbox.Command, op string) route {
	return boxRoute(ref).Check(sandbox.ValidateCommand(cmd)).Check(unsupportedIf(len(cmd.Env) != 0, op))
}
func execHTTPBody(cmd sandbox.Command) any {
	return struct {
		Command []string `json:"command"`
		Folder  string   `json:"folder,omitempty"`
	}{cmd.Argv, cmd.Dir}
}

type execResponse struct {
	ExitCode *int   `json:"exit_code"`
	Output   string `json:"output"`
	Error    string `json:"error"`
}

func consumeStream(body io.Reader, dst io.Writer) (*int, error) {
	const maxEventSize = 256 << 10
	var pending []byte
	buf := make([]byte, 32<<10)
	for {
		n, readErr := body.Read(buf)
		pending = append(pending, buf[:n]...)
		pos, marker := streamMarker(pending)
		end := pos
		if end < 0 {
			end = max(0, len(pending)-maxMarker+1)
		}
		if end > 0 {
			if err := execwire.Write(dst, pending[:end]); err != nil {
				return nil, streamFailure(err)
			}
			pending = pending[end:]
		}
		if pos >= 0 {
			if line, _, ok := bytes.Cut(pending[len(marker):], []byte("\n")); ok && len(line) <= maxEventSize {
				if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
					return decodeStreamEvent(marker, bytes.TrimSpace(data))
				}
			}
			if len(pending) > maxEventSize {
				return nil, streamFailure(errors.New("oversized Upstash command event"))
			}
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			readErr = nil
			if len(pending) != 0 {
				readErr = execwire.Write(dst, pending)
			}
		}
		return nil, streamFailure(readErr)
	}
}

func decodeStreamEvent(marker string, data []byte) (*int, error) {
	if marker == errorMarker {
		return nil, &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrTemporary, Outcome: sandbox.Confirmed, Cause: errors.New(string(data))}
	}
	var exit struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal(data, &exit); err != nil || exit.ExitCode == nil {
		return nil, streamFailure(err)
	}
	return exit.ExitCode, nil
}

func streamFailure(cause error) error {
	return &sandbox.Error{Op: "stream upstash box", Kind: sandbox.ErrUnknown, Outcome: sandbox.Unknown, Cause: cause}
}

func streamMarker(pending []byte) (int, string) {
	exit := bytes.Index(pending, []byte(exitMarker))
	err := bytes.Index(pending, []byte(errorMarker))
	if err >= 0 && (exit < 0 || err < exit) {
		return err, errorMarker
	}
	return exit, exitMarker
}

func Example_upstash_httpExecution() {
	ctx, c, ref := upstashExample()
	cmd := sandbox.Command{Argv: []string{"printf", "hello"}}
	demo.ValueOrExit(c.ExecBuffered(ctx, ref, cmd))
	demo.ValueOrExit(c.ExecCombinedStream(ctx, ref, cmd, io.Discard, io.Discard))
}
