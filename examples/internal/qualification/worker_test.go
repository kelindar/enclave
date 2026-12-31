package main

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
)

type installer struct {
	sandbox.Provider
	arch, fail, uploaded string
	calls                int
}

func (p *installer) Exec(_ context.Context, _ sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Result, error) {
	p.calls++
	if p.fail == cmd.Argv[0] {
		return sandbox.Result{}, errors.New(p.fail)
	}
	if p.fail == "unpack" && cmd.Argv[0] == "sh" {
		return sandbox.Result{ExitCode: new(1)}, nil
	}
	if p.fail == "gzip" && cmd.Argv[0] == "sh" {
		return sandbox.Result{}, nil
	}
	return sandbox.Result{Stdout: []byte(p.arch), ExitCode: new(0)}, nil
}

func (p *installer) WriteFile(_ context.Context, _ sandbox.SandboxRef, _ string, r io.Reader) error {
	if p.fail == uploadFailure {
		return errors.New(p.fail)
	}
	z, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(z)
	p.uploaded = string(data)
	return errors.Join(err, z.Close())
}

func TestWorkerInstall(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct{ arch, fail, want string }{
		{"unsupported", "", "amd64 or arm64"},
		{"x86_64", "uname", "uname"},
		{armArch, uploadFailure, uploadFailure},
		{"aarch64", "sh", "sh"},
		{armArch, "gzip", "could not unpack"},
		{armArch, "unpack", "could not unpack"},
		{"x86_64", "", "amd64"},
		{armArch, "", armArch},
	} {
		t.Run(tc.arch+tc.fail, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\nprintf %s \"$GOARCH\" > \"$4\"\n"), 0700))
			p := &installer{arch: tc.arch, fail: tc.fail}
			launch := uploadWorker(fixtureDir)
			for range 2 {
				cmd, err := launch.Start(t.Context(), p, sandbox.SandboxRef{}, agent.ModelConfig{}, agent.Token{})
				if tc.fail != "" || tc.arch == "unsupported" {
					require.ErrorContains(t, err, tc.want)
					return
				}
				require.NoError(t, err)
				require.Equal(t, []string{"/tmp/enclave-demo-eino"}, cmd.Argv)
				require.Equal(t, tc.want, p.uploaded)
			}
			require.Equal(t, 2, p.calls)
		})
	}
}

const (
	fixtureDir     = "/tmp"
	fixtureSprites = "sprites"
	armArch        = "arm64"
	uploadFailure  = "upload"
)

func TestWorkerBuildErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, tc := range []struct{ name, script, want string }{
		{"compiler", "exit 1", "exit status"},
		{"missing", "exit 0", "no such file"},
		{"copy", "/bin/mkdir \"$4\"", "directory"},
		{"compress", "/bin/mkdir \"$4.gz\"; : > \"$4\"", "directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0700))
			err := buildWorker(t.Context(), armArch, "fixture", nil)
			require.ErrorContains(t, err, tc.want)
		})
	}
	t.Setenv("TMPDIR", filepath.Join(dir, "absent"))
	require.ErrorIs(t, buildWorker(t.Context(), armArch, "fixture", nil), os.ErrNotExist)
}
