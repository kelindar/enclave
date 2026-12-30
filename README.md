<p align="center">
  <img src=".github/enclave.svg" width="280" alt="Enclave">
  <br>
  <img src="https://img.shields.io/github/go-mod/go-version/kelindar/enclave" alt="Go version">
  <a href="https://pkg.go.dev/github.com/kelindar/enclave"><img src="https://pkg.go.dev/badge/github.com/kelindar/enclave.svg" alt="Go reference"></a>
  <a href="https://github.com/kelindar/enclave/releases/latest"><img src="https://img.shields.io/github/v/release/kelindar/enclave" alt="SDK release"></a>
</p>

## Linux sandboxes for Go

`enclave` runs **commands and conversational agents in remote Linux workspaces**.
Create a temporary sandbox to test a pull request, or save a workspace and
reopen it when the next message arrives.

## Features

- **[Four drivers](#drivers)** share the same Go API. Install only the drivers you use.
- **[Workspace lifecycle](#workspace-lifecycle)** lets you delete a temporary sandbox on close or keep a named one across restarts.
- **[Commands and files](#commands-and-files)** support streaming, interactive terminals and binary transfers.
- **[Agent sessions](#agent-sessions)** stream events and resume conversations from saved history.

<p align="center">
  <img src=".github/lifecycle.svg" width="900" alt="By default Close requests deletion of an unnamed sandbox. A named sandbox survives Close and can be opened again with its saved reference.">
</p>

## Quick Start

Requires Go 1.26 or later. This example uses the new `Create` and `Close`
API on `main`. See the [migration guide](docs/api.md) if you use v0.1.0.

```sh
go get github.com/kelindar/enclave@main github.com/kelindar/enclave/driver/sprites@main
```

Set `SPRITES_TOKEN` in your environment. This example creates
a billable Sprite, prints its kernel version and requests deletion on return.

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

func run(ctx context.Context) error {
    box, err := enclave.Create(ctx, sprites.New(os.Getenv("SPRITES_TOKEN")))
    if err != nil {
        return err
    }
    defer box.Close()

    out, err := box.Run(ctx, "uname -sr")
    if err != nil {
        return err
    }
    fmt.Print(string(out))
    return nil
}
```

`Close` gives deletion its own 30-second timeout, even if the command timed
out. A bare `defer box.Close()` discards deletion errors. To report both
errors, use a named return `(err error)` and
`defer func() { err = errors.Join(err, box.Close()) }()`.

## Drivers

<!-- Sprites icon from https://github.com/superfly/sprites-docs/blob/main/images/favicon.svg -->

| Provider | Constructor | Example | Documentation |
|---|---|---|---|
| [<img src=".github/sprites.svg" width="24" alt=""> Sprites](https://sprites.dev/) | `sprites.New(token)` | [`sprites`](examples/sprites) | [Sprites docs](https://docs.sprites.dev/) |
| [<img src="https://avatars.githubusercontent.com/u/74989412?s=64" width="24" alt=""> Upstash Box](https://upstash.com/box) | `upstash.New(key)` | [`upstash`](examples/upstash) | [Box docs](https://upstash.com/docs/box) |
| [<img src="https://avatars.githubusercontent.com/u/325772665?s=64" width="24" alt=""> Munito](https://munito.ai/) | `munito.New(key)` | [`munito`](examples/munito) | [Munito docs](https://docs.munito.ai/) |
| [<img src="https://avatars.githubusercontent.com/u/314135?s=64" width="24" alt=""> Cloudflare](https://sandbox.cloudflare.com/) | `cloudflare.New(endpoint, token)` | [`cloudflare`](examples/cloudflare) | [Bridge setup](docs/cloudflare-bridge.md) · [SDK docs](https://developers.cloudflare.com/sandbox/) |

Pass options after the required credentials. For example, start a Munito
workspace from a template with internet access disabled.

```go
provider := munito.New(key, munito.WithTemplate("go"), munito.WithOffline())
```

All drivers accept `WithHTTPClient(client)` for API calls. Sprites, Munito
and Upstash also accept `WithEndpoint(url)`. Cloudflare requires its bridge
endpoint as the first argument. See [driver options](docs/api.md#provider-specific-features)
for snapshots, network policies and persistence.

Each driver is a Go module under `github.com/kelindar/enclave/driver/`.
Until the next release, use `@main` for both the SDK and the driver to get the options shown here.
Set `SPRITES_TOKEN`, `UPSTASH_BOX_API_KEY` or `MUNITO_API_KEY` for your
chosen provider. Cloudflare uses `ENCLAVE_CLOUDFLARE_URL` and
`ENCLAVE_CLOUDFLARE_TOKEN` for a deployed bridge.

From the repository root, run `go run ./examples/sprites` or replace
`sprites` with `upstash`, `munito` or `cloudflare`. The examples read
[environment variables](.env.example) before the local `.env` file.
They print a recovery name and reference, wait for provisioning, run a
command, verify a binary file and attempt deletion. Provider charges may apply.

See [testing a Go pull request](docs/pull-requests.md) for a complete example.
Live provider and worker coverage varies. Check the [qualification record](docs/coverage.md)
before choosing a driver.

## Workspace Lifecycle

| Call | What `Close()` does by default |
|---|---|
| `enclave.Create(ctx, provider)` | Deletes the temporary sandbox |
| `enclave.Create(ctx, provider, enclave.WithName(name))` | Keeps the named sandbox |
| `enclave.Open(ctx, provider, ref)` | Keeps the existing sandbox |

Save a fresh name and the provider account before provisioning. Save
`box.Ref()` after creation. The reference is serializable and identifies
the workspace when you reconnect.

```go
box, err := enclave.Create(ctx, provider, enclave.WithName(name))
if err != nil {
    return err
}
defer box.Close()
ref := box.Ref()
```

Later, pass the saved reference to `Open`. It checks the workspace without
creating or resuming it. Some providers return a pending sandbox. Check
`box.Status(ctx)` before sending work.

```go
box, err := enclave.Open(ctx, provider, ref)
if err != nil {
    return err
}
defer box.Close()
```

Both constructors accept `enclave.WithDeleteOnClose(true)` to delete on
close or `enclave.WithDeleteOnClose(false)` to keep the workspace. Use
`box.Delete(ctx)` for explicit deletion after all users finish. This disables
automatic deletion even if the request fails. Repeated calls to `Close`
return the same result.

### Recovery

A name becomes a Sprite name, Upstash box name, Cloudflare ID or Munito
idempotency key. Never reuse a Sprite name. A failed `Create` can return a
partial reference. Check the provider account before retrying. Closing a
partial handle never deletes the workspace.

Use `errors.As` to inspect `*enclave.Error`. Check `Category()` for the
failure reason. An `"unknown"` outcome means the operation may have taken
effect. Reconcile it before retrying, especially for agent prompts.

## Commands and Files

`Run` executes trusted scripts with `sh -c`. It returns stdout and reports
a nonzero or missing exit status or truncated stdout as an error.
Use `Exec` for argument vectors, a working directory or separate streams.

```go
result, err := box.Exec(ctx, enclave.Command{
    Argv:   []string{"go", "test", "./..."},
    Dir:    "/workspace",
    Stdout: os.Stdout,
    Stderr: os.Stderr,
})
```

Check `result.ExitCode` even when `err == nil`. A nil code means the exit
status is unknown. With no writers, `Exec` captures up to 1 MiB per stream.
With one writer, it discards the other stream.

Use `box.Read` and `box.Write` for small files. Stream larger transfers
with `box.File(path).Read(ctx, dst)` and `box.File(path).Write(ctx, src)`.
Transfers can be partial.

`box.Start` opens a process. Drain stdout and stderr concurrently, close
stdin, wait and close the process. `box.Terminal` merges both streams on
stdout. Read through EOF before calling `Wait`. Closing terminal stdin
disconnects the PTY.

## Agent Sessions

[Install the worker](docs/agent-guide.md) and configure its model. With
`enclave-eino` on the sandbox's PATH, import
`github.com/kelindar/enclave/agent` and start a session.

```go
session, err := agent.Create(box)
if err != nil {
    return err
}
defer session.Close()

result, err := session.Run(ctx, "Explain this project")
if err != nil {
    return err
}
fmt.Println(result.Text())
```

To select a model on the worker's configured endpoint and change the
instructions, pass options to `Create` or `Open`.

```go
opts := []agent.Option{
    agent.WithModel("gpt-5"),
    agent.WithInstructions("Review the changes and run the tests."),
}
session, err := agent.Create(box, opts...)
```

`result.Text()` joins the text blocks in order. Use `result.Output` for
attachments and other content. For streaming, pass `agent.OnEvent(onEvent)`
after the prompt. Save the reference synchronously at `agent.SessionReady`.
Returning an error at that point prevents dispatch. Cancel a turn through its context.
Closing a session releases the worker connection and leaves the sandbox intact.

`Run` keeps completed turns in memory. To own the transcript, use
`session.Turn(ctx, agent.Turn{ID: id, Input: blocks, History: history}, agent.OnEvent(onEvent))`.
Save the returned delta once when `err == nil && result.Complete()`.
Keep retained messages immutable.

After a restart, call `enclave.Open(ctx, provider, saved.Sandbox)` followed
by `agent.Open(box, saved, opts...)`. Supply a non-nil transcript on the
first resumed Eino turn and every subsequent turn. An empty slice starts
with no history. See the [agent example](examples/agent/main.go) and
[chat runner](internal/qualification/chatrunner/runner.go).

## Testing

Run `./scripts/test.sh` and `./scripts/test.sh -race` to cover the SDK, examples and four driver modules. The Go workspace lets you run the examples from the repository root. Use `GOWORK=off go test ./...` to test the SDK in isolation. The [qualification record](docs/coverage.md) describes opt-in live tests and remaining gaps.

## Publishing a release

In [Actions → Release](https://github.com/kelindar/enclave/actions/workflows/release.yml), select **Run workflow** on the default branch and enter the next stable version, including the `v` prefix. The workflow tests the workspace, tags the SDK, then updates and tests each driver against the published SDK. It pushes one dependency commit and all driver tags together. The default branch must allow pushes from GitHub Actions.

For example, `v0.1.1` produces an SDK release titled `v0.1.1` and an Upstash release titled `v0.1.1-upstash` with the Go module tag `driver/upstash/v0.1.1`. The SDK stays marked as latest.

If publishing is interrupted, re-run the original workflow run to use the same source commit. Existing tags stay in place and the workflow skips published releases.
