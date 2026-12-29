package conformance

import (
	"bufio"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

const DuplexScript = `while IFS= read -r line; do printf '%s\n' "$line"; printf 'diagnostic\n' >&2; done; exit 7`

// Process checks the actual duplex path without a model or ACP agent.
func Process(t *testing.T, provider sandbox.ProcessOpener, ref sandbox.SandboxRef) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	process, err := provider.OpenProcess(ctx, ref, sandbox.Command{Argv: []string{"sh", "-c", DuplexScript}})
	require.NoError(t, err)
	require.NoError(t, CheckDuplex(process))
}

// CheckDuplex verifies two independent round trips followed by EOF and exit.
func CheckDuplex(process sandbox.Process) error {
	defer process.Close()
	type output struct {
		data []byte
		err  error
	}
	stderr := make(chan output, 1)
	go func() { data, err := io.ReadAll(process.Stderr()); stderr <- output{data, err} }()
	reader := bufio.NewReader(process.Stdout())
	for _, line := range []string{"first\n", "second\n"} {
		if _, err := io.WriteString(process.Stdin(), line); err != nil {
			return err
		}
		got, err := reader.ReadString('\n')
		if err != nil {
			return err
		}
		if got != line {
			return errors.New("raw process echo differs from input")
		}
	}
	if err := process.Stdin().Close(); err != nil {
		return err
	}
	remaining, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	diagnostic := <-stderr
	if diagnostic.err != nil {
		return diagnostic.err
	}
	result, err := process.Wait()
	if err != nil {
		return err
	}
	if len(remaining) != 0 || string(diagnostic.data) != "diagnostic\ndiagnostic\n" || result.ExitCode == nil || *result.ExitCode != 7 {
		return errors.New("raw process output or exit status differs from expected values")
	}
	return nil
}
