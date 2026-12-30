package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
)

// Run uses provider.Create when create is nil.
func Run(provider sandbox.Provider, recoveryInput string, create func(context.Context) (sandbox.SandboxRef, error)) error {
	return WithSandbox(provider, recoveryInput, create, func(ctx context.Context, ref sandbox.SandboxRef, _ sandbox.Status) error {
		return checkSandbox(ctx, provider, ref)
	})
}

func WithSandbox(provider sandbox.Provider, recoveryInput string, create func(context.Context) (sandbox.SandboxRef, error), check func(context.Context, sandbox.SandboxRef, sandbox.Status) error) (err error) {
	interrupt, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupt, 4*time.Minute)
	defer cancel()

	if recoveryInput != "" {
		fmt.Fprintf(os.Stderr, "Create recovery input: %s\n", recoveryInput)
	}
	var ref sandbox.SandboxRef
	if create == nil {
		ref, err = provider.Create(ctx, sandbox.CreateOptions{RequestID: recoveryInput})
	} else {
		ref, err = create(ctx)
	}
	if err != nil {
		return fmt.Errorf("create sandbox: %w", err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if deleteErr := provider.Delete(cleanup, ref); deleteErr != nil {
			err = errors.Join(err, fmt.Errorf("delete sandbox %s: %w", ref.ID, deleteErr))
			return
		}
		fmt.Printf("Deleted sandbox %s (name: %s)\n", ref.ID, ref.Name)
	}()
	encoded, err := json.Marshal(ref)
	if err != nil {
		return fmt.Errorf("encode sandbox reference: %w", err)
	}
	fmt.Printf("Sandbox reference: %s\n", encoded)

	var saved sandbox.SandboxRef
	if err := json.Unmarshal(encoded, &saved); err != nil {
		return fmt.Errorf("load sandbox reference: %w", err)
	}
	status, err := WaitForProvisioning(ctx, provider, saved)
	if err != nil {
		return err
	}
	return check(ctx, saved, status)
}

func checkSandbox(ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef) error {
	result, err := provider.Exec(ctx, ref, sandbox.Command{Argv: []string{"uname", "-a"}})
	if err != nil {
		return fmt.Errorf("run uname: %w", err)
	}
	fmt.Print(string(result.Stdout))
	fmt.Fprint(os.Stderr, string(result.Stderr))
	if result.ExitCode == nil || *result.ExitCode != 0 {
		return errors.New("uname did not exit successfully")
	}

	const file = "/tmp/enclave-example.bin"
	payload := []byte{'h', 'i', 0, 0xff, '\n'}
	if err := provider.WriteFile(ctx, ref, file, bytes.NewReader(payload)); err != nil {
		return fmt.Errorf("write example file: %w", err)
	}
	if err := CheckFileContents(ctx, provider, ref, file, string(payload)); err != nil {
		return fmt.Errorf("verify example file: %w", err)
	}
	fmt.Printf("Verified %d file bytes\n", len(payload))
	if opener, ok := provider.(sandbox.ProcessOpener); ok {
		if err := CheckProcess(ctx, opener, ref); !errors.Is(err, sandbox.ErrUnsupported) {
			return err
		}
		fmt.Println("Raw process capability unavailable on this provider configuration")
	}
	return nil
}

func CheckFileContents(ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef, path, want string) error {
	var content bytes.Buffer
	if err := provider.ReadFile(ctx, ref, path, &content); err != nil {
		return err
	}
	if content.String() != want {
		return errors.New("file contents differ from the expected version")
	}
	return nil
}

func WaitForProvisioning(ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef) (sandbox.Status, error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		status, err := provider.Status(ctx, ref)
		if err != nil {
			return status, fmt.Errorf("check sandbox status: %w", err)
		}
		switch status.State {
		case sandbox.Failed:
			return status, fmt.Errorf("sandbox provisioning failed (%s)", status.Native)
		case sandbox.Pending:
			select {
			case <-ctx.Done():
				return status, fmt.Errorf("wait for sandbox: %w", ctx.Err())
			case <-ticker.C:
			}
		default:
			return status, nil
		}
	}
}

// Must and Check keep error handling visible in the compile-checked examples.
func Must[T any](value T, err error) T {
	Check(err)
	return value
}

func Check(err error) {
	if err != nil {
		panic(err)
	}
}
