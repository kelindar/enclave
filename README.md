# Enclave

Run commands and conversational agents in remote Linux workspaces from Go 1.26+. Enclave supports Sprites, Upstash, Munito and a Cloudflare bridge.

This preview changes the public API. See the [migration guide and API inventory](docs/api.md). Local fixtures cover all four adapters. Live worker qualification is partial. See [coverage](docs/coverage.md) before choosing a provider.

## Run a command

This example uses `Sandbox.Cleanup`, added after v0.1.0. Install with `go get github.com/kelindar/enclave@main github.com/kelindar/enclave/driver/sprites` and export `SPRITES_TOKEN`. This program creates a billable Sprite and attempts deletion even if the command fails.

```go
package main

import (
    "context"
    "fmt"
    "log"
    "os"
    "time"

    "github.com/kelindar/enclave"
    "github.com/kelindar/enclave/driver/sprites"
)

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
    defer cancel()
    if err := run(ctx); err != nil {
        log.Fatal(err)
    }
}

func run(ctx context.Context) (err error) {
    box, err := enclave.New(ctx, sprites.New(os.Getenv("SPRITES_TOKEN")))
    if err != nil {
        return err
    }
    defer box.Cleanup(ctx, &err)

    out, err := box.Run(ctx, "uname -sr")
    if err != nil {
        return err
    }
    fmt.Print(string(out))
    return nil
}
```

Use `defer box.Cleanup(ctx, &err)` only for disposable workspaces. It gives deletion 30 seconds even if the command timed out and adds any deletion failure to the named return error. For a persistent workspace, call `box.Delete(ctx)` when you are done with it.

`Run` uses `sh -c` for trusted scripts. It returns stdout and reports nonzero or missing exit status and truncated stdout as errors. Use `box.Exec(ctx, enclave.Command{Argv: args})` for untrusted arguments, environment variables, a working directory or detailed exit status. Set `Command.Stdout` or `Command.Stderr` to stream output. The other stream is discarded unless you also set its writer. With neither set, `Exec` captures both. Inspect `Result.ExitCode` even on success. A nil code means the status is unknown. Captured output is limited to 1 MiB per stream.

Use `Read` and `Write` for small files, or `box.File(path).Read(ctx, dst)` and `box.File(path).Write(ctx, src)` to stream them. Partial transfers are possible. `Start` opens a process. Drain stdout and stderr concurrently, close stdin for EOF, wait and close the process. `Terminal` returns the same process type with merged output on `Stdout`. Read through EOF before calling `Wait`. Closing terminal stdin disconnects the PTY.

## Run an agent

[Install the worker](docs/agent-guide.md) and configure its model. For a workspace with a preconfigured `enclave-eino` executable on PATH, import `github.com/kelindar/enclave/agent` and use the following pattern.

```go
session, err := agent.New(box, agent.Config{})
if err != nil {
    return err
}
defer session.Close()

result, err := session.Run(ctx, "Explain this project", onEvent)
```

Use `nil` for `onEvent` to discard events. To resume a conversation later, persist the reference synchronously at `agent.SessionReady` before the prompt is dispatched. Return an error from the callback to prevent dispatch. Cancel via the turn context. Closing a session releases its worker connection and leaves the sandbox intact.

`Run` keeps completed Eino turns in memory. Keep the messages immutable. For application-owned history, use `Turn` with `agent.Turn{ID: id, Input: blocks, History: history}`. Save the returned message delta once when `err == nil && result.Complete()`. After a restart call `enclave.Open(ctx, provider, saved.Sandbox)`, then `agent.Open(box, saved, config)`. Supply a non-nil transcript on the first resumed Eino turn. An empty slice explicitly selects an empty transcript.

The [chat runner example](internal/qualification/chatrunner/runner.go) shows how to persist session readiness, publish events and commit a completed message delta. After supplying explicit history, keep supplying it on every Eino turn. Enclave leaves that transcript with the application.

## Providers and examples

Run these from the module root. The four disposable examples read the root `.env` and prefer exported variables. Each prints its recovery name and reference, waits for provisioning, runs a command, verifies a binary file and attempts cleanup. Provider charges may apply.

| Provider | Constructor | Example | Environment |
|---|---|---|---|
| Sprites | `sprites.New(token)` | `go run ./examples/sprites` | `SPRITES_TOKEN` |
| Upstash | `upstash.New(key)` | `go run ./examples/upstash` | `UPSTASH_BOX_API_KEY`, optional `UPSTASH_BOX_BASE_URL` |
| Munito | `munito.New(key)` | `go run ./examples/munito` | `MUNITO_API_KEY`, optional `MUNITO_ENDPOINT` |
| Cloudflare | `cloudflare.New(endpoint, token)` | `go run ./examples/cloudflare` | `ENCLAVE_CLOUDFLARE_URL`, `ENCLAVE_CLOUDFLARE_TOKEN` |

Cloudflare requires a [deployed bridge](docs/cloudflare-bridge.md). See also [Go pull request tests](docs/pull-requests.md) and the [agent example](examples/agent/main.go) for an existing Sprite.

## Recovery

For durable provisioning, save a fresh name and account information before calling `enclave.New(ctx, provider, name)`. The adapters use the name as a Sprite name, an Upstash box name, a Cloudflare ID or a Munito idempotency key. Check the provider account after uncertain creation. A non-nil box returned with an error may contain only a partial reference. Never reuse a Sprite name. Save `box.Ref()` after successful creation and reconnect with `enclave.Open`. Some providers return a pending sandbox. Check `box.Status(ctx)` before sending work.

Inspect `*enclave.Error` with `errors.As`. Use `Category()` for the failure reason. An `"unknown"` outcome means the remote operation may have happened. Reconcile it before retrying. Never replay uncertain prompts automatically. Coordinate deletion with all active users of the sandbox.

## Verification

Run `./scripts/test.sh` and `./scripts/test.sh -race` to cover the SDK, examples and four driver modules. The Go workspace lets you run the examples from the repository root. Use `GOWORK=off go test ./...` to test the SDK in isolation. The [qualification record](docs/coverage.md) describes opt-in live tests and remaining gaps.

## Publishing a release

In [Actions → Release](https://github.com/kelindar/enclave/actions/workflows/release.yml), select **Run workflow** on the default branch and enter the next stable version, including the `v` prefix. The workflow tests the workspace, tags the SDK, then updates and tests each driver against the published SDK. It pushes one dependency commit and all driver tags together. The default branch must allow pushes from GitHub Actions.

For example, `v0.1.1` produces an SDK release titled `v0.1.1` and an Upstash release titled `v0.1.1-upstash` with the Go module tag `driver/upstash/v0.1.1`. The SDK stays marked as latest.

If publishing is interrupted, re-run the original workflow run to use the same source commit. Existing tags stay in place and the workflow skips published releases.
