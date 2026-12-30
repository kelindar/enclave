package demo

import (
	"context"
	"fmt"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
)

// CheckProcess exercises stdin, separate output, EOF and the observed exit code.
func CheckProcess(ctx context.Context, provider sandbox.ProcessOpener, ref sandbox.SandboxRef) error {
	p, err := provider.OpenProcess(ctx, ref, sandbox.Command{Argv: []string{"sh", "-c", conformance.DuplexScript}})
	if err != nil {
		return err
	}
	if err := conformance.CheckDuplex(p); err != nil {
		return err
	}
	fmt.Println("Verified raw process stdin, stdout, stderr, EOF and exit code 7")
	return nil
}

// Resume illustrates the optional explicit wake capability.
func Resume(ctx context.Context, provider sandbox.SandboxResumer, ref sandbox.SandboxRef) {
	Check(provider.ResumeSandbox(ctx, ref))
}
