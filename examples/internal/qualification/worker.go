package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
)

// The demo has one sandbox. Install once per invocation, even across cold turns.
func uploadWorker(cwd string) agent.Launch {
	var launch agent.Launch
	return agent.Launch{Eino: true, Validate: agent.ValidateEino, Start: func(ctx context.Context, p sandbox.Provider, ref sandbox.SandboxRef, model agent.ModelConfig, token agent.Token) (sandbox.Command, error) {
		if launch.Start == nil {
			worker, err := installWorker(ctx, p, ref)
			if err != nil {
				fmt.Fprintln(os.Stderr, "Install Eino worker:", err)
				return sandbox.Command{}, err
			}
			launch = agent.EinoLaunch(sandbox.Command{Argv: []string{worker}, Dir: cwd})
		}
		return launch.Start(ctx, p, ref, model, token)
	}}
}

func installWorker(ctx context.Context, p sandbox.Provider, ref sandbox.SandboxRef) (string, error) {
	result, err := p.Exec(ctx, ref, sandbox.Command{Argv: []string{"uname", "-m"}})
	if err != nil {
		return "", err
	}
	var arch string
	switch strings.TrimSpace(string(result.Stdout)) {
	case "x86_64":
		arch = "amd64"
	case "arm64", "aarch64":
		arch = "arm64"
	default:
		return "", errors.New("expected an amd64 or arm64 Linux sandbox")
	}
	fmt.Fprintf(os.Stderr, "Building and uploading Eino for linux/%s…\n", arch)
	const worker = "/tmp/enclave-demo-eino"
	upload := func(r io.Reader) error { return p.WriteFile(ctx, ref, worker+".gz", r) }
	if err := buildWorker(ctx, arch, "github.com/kelindar/enclave/cmd/enclave-eino", upload); err != nil {
		return "", err
	}
	result, err = p.Exec(ctx, ref, sandbox.Command{Argv: []string{"sh", "-c", `set -e
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
gzip -dc "$1.gz" > "$tmp"
chmod 700 "$tmp"
mv -f "$tmp" "$1"
rm -f "$1.gz"`, "install", worker}})
	if err != nil {
		return "", err
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		return "", errors.New("sandbox could not unpack the worker with gzip")
	}
	return worker, nil
}

func buildWorker(ctx context.Context, arch, pkg string, upload func(io.Reader) error) error {
	dir, err := os.MkdirTemp("", "enclave-worker-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	binary := filepath.Join(dir, "worker")
	build := exec.CommandContext(ctx, "go", "build", "-ldflags=-s -w", "-o", binary, pkg)
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return err
	}
	src, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer src.Close()
	compressed, err := os.Create(binary + ".gz")
	if err != nil {
		return err
	}
	defer compressed.Close()
	writer := gzip.NewWriter(compressed)
	if _, err := io.Copy(writer, src); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	if _, err := compressed.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return upload(compressed)
}
