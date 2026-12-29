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

	"github.com/kelindar/enclave"
	env "github.com/kelindar/enclave/internal/demoenv"
)

// WithSandbox always attempts deletion after confirmed creation.
func WithSandbox(p enclave.Provider, name string, run func(context.Context, *enclave.Sandbox) error) (err error) {
	interrupt, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupt, 4*time.Minute)
	defer cancel()
	fmt.Fprintln(os.Stderr, "Recovery name", name)
	box, err := enclave.Create(ctx, p, name)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer stop()
		err = errors.Join(err, box.Delete(cleanup))
	}()
	if err := json.NewEncoder(os.Stdout).Encode(box.Ref()); err != nil {
		return err
	}
	for {
		status, err := box.Status(ctx)
		if err != nil {
			return err
		}
		switch status.State {
		case enclave.Failed:
			return fmt.Errorf("provisioning failed (%s)", status.Native)
		case enclave.Pending:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		default:
			return run(ctx, box)
		}
	}
}

func Check(p enclave.Provider) error {
	return WithSandbox(p, env.Name(), func(ctx context.Context, box *enclave.Sandbox) error {
		out, err := box.Run(ctx, "uname -a")
		if err != nil {
			return err
		}
		fmt.Print(string(out))
		const path = "/tmp/enclave-example.bin"
		data := []byte{'h', 'i', 0, 0xff}
		if err := box.Write(ctx, path, data); err != nil {
			return err
		}
		got, err := box.Read(ctx, path)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, got) {
			return errors.New("file contents changed")
		}
		return nil
	})
}
