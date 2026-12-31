package demo

import (
	"context"
	"io"
	"testing"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
)

func TestDemoLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit int
	}{{"round trip", 0}, {"command fails", 7}} {
		t.Run(tc.name, func(t *testing.T) {
			client := &exampleSandbox{exit: tc.exit}
			err := Run(client, "demo", nil)
			if tc.exit == 0 {
				assert.NoError(t, err)
				assert.Equal(t, []byte{'h', 'i', 0, 0xff, '\n'}, client.file)
			} else {
				assert.ErrorContains(t, err, "uname did not exit successfully")
				assert.Empty(t, client.file)
			}
			assert.Equal(t, 1, client.deletes)
		})
	}
}

type exampleSandbox struct {
	fail          string
	file          []byte
	exit, deletes int
}

func (*exampleSandbox) Create(context.Context, sandbox.CreateOptions) (sandbox.SandboxRef, error) {
	return sandbox.SandboxRef{Provider: "fixture", ID: "demo"}, nil
}

func (*exampleSandbox) Status(context.Context, sandbox.SandboxRef) (sandbox.Status, error) {
	return sandbox.Status{State: sandbox.Running}, nil
}

func (p *exampleSandbox) Exec(context.Context, sandbox.SandboxRef, sandbox.Command) (sandbox.Result, error) {
	switch p.fail {
	case "exec":
		return sandbox.Result{}, io.ErrUnexpectedEOF
	case "status":
		return sandbox.Result{}, nil
	}
	return sandbox.Result{ExitCode: &p.exit}, nil
}

func (p *exampleSandbox) WriteFile(_ context.Context, _ sandbox.SandboxRef, _ string, src io.Reader) (err error) {
	if p.fail == "write" {
		return io.ErrShortWrite
	}
	p.file, err = io.ReadAll(src)
	return err
}

func (p *exampleSandbox) ReadFile(_ context.Context, _ sandbox.SandboxRef, _ string, dst io.Writer) error {
	if p.fail == "read" {
		return io.ErrUnexpectedEOF
	}
	_, err := dst.Write(p.file)
	return err
}

func (p *exampleSandbox) Delete(context.Context, sandbox.SandboxRef) error {
	p.deletes++
	if p.fail == "delete" {
		return sandbox.ErrTemporary
	}
	return nil
}

func TestDemoErrors(t *testing.T) {
	for fail, want := range map[string]string{"exec": "run uname", "status": "did not exit", "read": "verify example", "write": "write example", "delete": "delete sandbox"} {
		t.Run(fail, func(t *testing.T) {
			p := &exampleSandbox{fail: fail}
			assert.ErrorContains(t, Run(p, "demo", nil), want)
			assert.Equal(t, 1, p.deletes)
		})
	}
}
