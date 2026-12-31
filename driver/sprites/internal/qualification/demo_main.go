package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"

	"github.com/kelindar/enclave/driver/sprites/internal/sprites"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

func main() {
	env := demo.MustLoadEnv("SPRITES_TOKEN")
	token := env.Get("SPRITES_TOKEN")
	client := demo.ValueOrExit(newClient(env))
	name := demo.ValueOrExit(sprites.NewName("enclave-example"))
	err := demo.WithSandbox(client, name, nil, func(ctx context.Context, saved sandbox.SandboxRef, status sandbox.Status) error {
		return walkthrough(ctx, client, saved, status)
	})
	reportRequest(err, token)
	demo.ExitOnError(err)
}

func reportRequest(err error, token string) {
	var failure *sandbox.Error
	if errors.As(err, &failure) && failure.RequestID != "" && !strings.Contains(failure.RequestID, token) {
		log.Printf("Fly request ID: %q", failure.RequestID)
	}
}

func walkthrough(ctx context.Context, client *sprites.Client, saved sandbox.SandboxRef, status sandbox.Status) error {
	fmt.Printf("Created Sprite %s (name: %s, status: %s)\n", saved.ID, saved.Name, status.Native)
	if err := demo.CheckProcess(ctx, client, saved); err != nil {
		return fmt.Errorf("verify raw process: %w", err)
	}
	const file = "/home/sprite/enclave-example.txt"
	const original = "original file contents\n"
	if err := client.WriteFile(ctx, saved, file, strings.NewReader(original)); err != nil {
		return fmt.Errorf("write original file: %w", err)
	}

	fmt.Println("Streaming a command with separate stdout and stderr:")
	result, err := client.ExecStream(ctx, saved, sandbox.Command{Argv: []string{
		"sh", "-c", `cat "$1" && printf 'message on stderr\n' >&2 && exit 7`, "enclave-example", file,
	}}, os.Stdout, os.Stderr)
	if err := checkExit(result, err); err != nil {
		return err
	}

	// Keep the concrete client for Fly-specific checkpoint operations.
	const comment = "before editing the example file"
	fmt.Println("Creating a Fly checkpoint")
	if _, err := client.CreateCheckpoint(ctx, saved, comment); err != nil {
		return fmt.Errorf("create checkpoint: %w", err)
	}
	checkpoints, err := client.ListCheckpoints(ctx, saved, sprites.CheckpointListOptions{})
	if err != nil {
		return fmt.Errorf("list checkpoints: %w", err)
	}
	index := slices.IndexFunc(checkpoints, func(checkpoint sprites.Checkpoint) bool {
		return checkpoint.Comment == comment
	})
	if index < 0 || checkpoints[index].ID == "" {
		return errors.New("new checkpoint was not found in the list")
	}
	checkpointID := checkpoints[index].ID

	const changed = "edited after checkpoint\n"
	if err := client.WriteFile(ctx, saved, file, strings.NewReader(changed)); err != nil {
		return fmt.Errorf("overwrite file: %w", err)
	}
	if err := demo.CheckFileContents(ctx, client, saved, file, changed); err != nil {
		return fmt.Errorf("check edited file: %w", err)
	}
	fmt.Printf("Verified the edit. Restoring checkpoint %s\n", checkpointID)
	if _, err := client.RestoreCheckpoint(ctx, saved, checkpointID); err != nil {
		return fmt.Errorf("restore checkpoint: %w", err)
	}
	if err := demo.CheckFileContents(ctx, client, saved, file, original); err != nil {
		return fmt.Errorf("check restored file: %w", err)
	}
	fmt.Println("Verified the original file contents after restore")
	return nil
}

func checkExit(result sandbox.Result, err error) error {
	if err != nil {
		return fmt.Errorf("stream command: %w", err)
	}
	if result.ExitCode == nil || *result.ExitCode != 7 {
		return errors.New("expected the command to exit with code 7")
	}
	fmt.Printf("Command exited with code %d\n", *result.ExitCode)
	return nil
}

func newClient(env demo.Env) (*sprites.Client, error) {
	return sprites.New(sprites.Config{Token: env.Get("SPRITES_TOKEN")})
}
