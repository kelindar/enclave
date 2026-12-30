package main

import (
	"context"
	"testing"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type unknownArchitecture struct{ sandbox.Provider }

func (unknownArchitecture) Exec(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Result, error) {
	return sandbox.Result{Stdout: []byte("unsupported"), ExitCode: new(0)}, nil
}

func TestWorkerArchitecture(t *testing.T) {
	_, err := installWorker(t.Context(), unknownArchitecture{}, sandbox.SandboxRef{})
	require.ErrorContains(t, err, "amd64 or arm64")
}
