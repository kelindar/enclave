// Run a command and verify a binary file in a temporary sandbox.
package main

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
	"github.com/kelindar/enclave/driver/cloudflare"
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/driver/sprites"
	"github.com/kelindar/enclave/driver/upstash"
	env "github.com/kelindar/enclave/internal/demoenv"
)

func main() {
	if len(os.Args) != 2 {
		env.ExitOnError(errors.New("usage: sandbox sprites|munito|upstash|cloudflare"))
	}
	p, err := provider(os.Args[1])
	env.ExitOnError(err)
	env.ExitOnError(run(p, env.Name()))
}

func provider(name string) (enclave.Provider, error) {
	switch name {
	case "sprites":
		e := env.MustLoadEnv("SPRITES_TOKEN")
		return sprites.New(e.Get("SPRITES_TOKEN")), nil
	case "munito":
		e := env.MustLoadEnv("MUNITO_API_KEY")
		return munito.New(e.Get("MUNITO_API_KEY"), munito.WithEndpoint(e.Get("MUNITO_ENDPOINT"))), nil
	case "upstash":
		e := env.MustLoadEnv("UPSTASH_BOX_API_KEY")
		return upstash.New(e.Get("UPSTASH_BOX_API_KEY"), upstash.WithEndpoint(e.Get("UPSTASH_BOX_BASE_URL")), upstash.WithRuntime("node")), nil
	case "cloudflare":
		e := env.MustLoadEnv("ENCLAVE_CLOUDFLARE_URL", "ENCLAVE_CLOUDFLARE_TOKEN")
		return cloudflare.New(e.Get("ENCLAVE_CLOUDFLARE_URL"), e.Get("ENCLAVE_CLOUDFLARE_TOKEN")), nil
	default:
		return enclave.Provider{}, fmt.Errorf("unknown provider %q", name)
	}
}

func run(p enclave.Provider, name string) (err error) {
	interrupt, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(interrupt, 4*time.Minute)
	defer cancel()
	fmt.Fprintln(os.Stderr, "Recovery name", name)
	box, err := enclave.Create(ctx, p, enclave.WithName(name), enclave.WithDeleteOnClose(true))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, box.Close()) }()
	if err := json.NewEncoder(os.Stdout).Encode(box.Ref()); err != nil {
		return err
	}
	for {
		status, err := box.Status(ctx)
		if err != nil {
			return err
		}
		switch status.State {
		case "failed":
			return fmt.Errorf("provisioning failed (%s)", status.Native)
		case "pending":
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		default:
			return check(ctx, box)
		}
	}
}

func check(ctx context.Context, box *enclave.Sandbox) error {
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
}
