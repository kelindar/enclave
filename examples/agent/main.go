// Run a prompt in an existing Sprite with a configured enclave-eino worker.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	"github.com/kelindar/enclave/driver/sprites"
)

func main() {
	if err := run(sprites.New(os.Getenv("SPRITES_TOKEN")), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(provider enclave.Provider, args []string) error {
	if len(args) != 2 {
		return errors.New("provide a JSON sandbox reference and a prompt")
	}
	var ref enclave.Ref
	if err := json.Unmarshal([]byte(args[0]), &ref); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	box, err := enclave.Open(ctx, provider, ref)
	if err != nil {
		return err
	}
	session, err := agent.Create(box)
	if err != nil {
		return err
	}
	result, err := session.Run(ctx, args[1], printSession)
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(result)
	}
	return errors.Join(err, session.Close())
}

func printSession(e agent.Event) error {
	if e.Type == agent.SessionReady {
		return json.NewEncoder(os.Stderr).Encode(e.Session)
	}
	return nil
}
