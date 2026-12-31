package execwire

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

func TestProcessDuplex(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	input, writer := io.Pipe()
	process := NewProcess(ctx, func() error { _ = input.Close(); return writer.Close() }, func(data []byte) error { _, err := writer.Write(data); return err }, writer.Close, func(stdout, stderr io.Writer) (sandbox.Result, error) {
		if _, err := io.WriteString(stderr, "diagnostic"); err != nil {
			return sandbox.Result{}, err
		}
		if _, err := io.Copy(stdout, input); err != nil {
			return sandbox.Result{}, err
		}
		return sandbox.Result{ExitCode: new(7)}, nil
	})
	defer process.Close()
	errout := make(chan []byte, 1)
	go func() { data, _ := io.ReadAll(process.Stderr()); errout <- data }()
	for _, size := range []int{10, 1<<20 + 39} {
		data := bytes.Repeat([]byte{0, 255, 8, 10}, size)
		write := make(chan error, 1)
		go func() { _, err := process.Stdin().Write(data); write <- err }()
		got := make([]byte, len(data))
		_, err := io.ReadFull(process.Stdout(), got)
		require.NoError(t, err)
		require.NoError(t, <-write)
		require.Equal(t, data, got)
	}
	require.NoError(t, process.Stdin().Close())
	_, err := io.ReadAll(process.Stdout())
	require.NoError(t, err)
	require.Equal(t, []byte("diagnostic"), <-errout)
	result, err := process.Wait()
	require.NoError(t, err)
	require.Equal(t, new(7), result.ExitCode)
}

func TestCloseUnblocksOutput(t *testing.T) {
	started := make(chan struct{})
	var closes atomic.Int32
	process := NewProcess(t.Context(), func() error { closes.Add(1); return nil }, func([]byte) error { return nil }, func() error { return nil }, func(stdout, stderr io.Writer) (sandbox.Result, error) {
		close(started)
		_, err := stdout.Write([]byte("blocked"))
		return sandbox.Result{}, err
	})
	<-started
	require.NoError(t, process.Close())
	result, err := process.Wait()
	require.Error(t, err)
	require.Nil(t, result.ExitCode)
	require.NoError(t, process.Close())
	require.Equal(t, int32(1), closes.Load())
}

func TestProcessCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	closed := make(chan struct{})
	p := NewProcess(ctx, func() error { close(closed); return nil }, nil, func() error { return nil }, func(io.Writer, io.Writer) (sandbox.Result, error) {
		<-closed
		return sandbox.Result{}, ctx.Err()
	})
	require.NoError(t, p.Stdin().Close())
	require.NoError(t, p.Stdin().Close())
	_, err := p.Stdin().Write([]byte("late"))
	require.ErrorIs(t, err, io.ErrClosedPipe)
	cancel()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not close transport")
	}
	_, err = p.Wait()
	require.ErrorIs(t, err, context.Canceled)
}
