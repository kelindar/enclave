<p align="center">
  <img src=".github/enclave.png" width="300" alt="Enclave">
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
  <img src=".github/architecture.svg" width="900" alt="The Go application uses the Enclave SDK and one provider driver to run commands, access files and optionally run an ACP worker in a remote Linux sandbox.">
</p>

## Quick Start

Requires Go 1.26 or later. Install the SDK and the driver you use.
Upgrading from v0.1.0? See the [v0.2.0 migration guide](https://github.com/kelindar/enclave/blob/v0.2.0/docs/api.md).

```sh
go get github.com/kelindar/enclave@v0.2.0 github.com/kelindar/enclave/driver/sprites@v0.2.0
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

| Provider | Constructor | Documentation |
|---|---|---|
| [<img src=".github/sprites.svg" width="24" alt=""> Sprites 2](https://sprites.dev/) | `sprites.New(token)` | [Sprites 2 docs](https://docs.fly.io/sprites) |
| [<img src=".github/upstash.svg" width="24" alt=""> Upstash Box](https://upstash.com/box) | `upstash.New(key)` | [Box docs](https://upstash.com/docs/box) |
| [<img src=".github/munito.svg" width="88" alt="Munito">](https://munito.ai/) | `munito.New(key)` | [Munito docs](https://docs.munito.ai/) |
| [<img src=".github/cloudflare.png" width="24" alt=""> Cloudflare](https://sandbox.cloudflare.com/) | `cloudflare.New(endpoint, token)` | [Bridge setup](driver/cloudflare/README.md) · [SDK docs](https://developers.cloudflare.com/sandbox/) |

Pass options after the required credentials. For example, start a Munito
workspace from a template with internet access disabled.

```go
provider := munito.New(key, munito.WithTemplate("go"), munito.WithOffline())
```

All drivers accept `WithHTTPClient(client)` for API calls. Sprites, Munito
and Upstash also accept `WithEndpoint(url)`. Cloudflare requires its bridge
endpoint as the first argument. Upstash supports `WithRuntime`, `WithSnapshot`,
`WithHeaders` and `WithAllowedDomains`. Munito offers `WithPersistent()`.
Use `sprites.AllowDomains(ctx, box, hosts)` to update a Sprite's network policy.

Set `SPRITES_TOKEN`, `UPSTASH_BOX_API_KEY` or `MUNITO_API_KEY`. Cloudflare
requires `ENCLAVE_CLOUDFLARE_URL` and `ENCLAVE_CLOUDFLARE_TOKEN`.
The [sandbox example](examples/sandbox) reads the environment first and
falls back to a local [`.env`](.env.example). From the repository root, run

```sh
go run ./examples/sandbox sprites
```

Choose `sprites`, `upstash`, `munito` or `cloudflare`. The example prints a
recovery reference, runs a command, checks a binary file and requests deletion.
Provider charges may apply.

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

### Create from a prepared environment

Select a source for one call with `enclave.WithTemplate`. The same provider can
create different environments concurrently. Save the account and a fresh,
never-reused name before calling Create.

```go
provider := sprites.New(token)
box, err := enclave.Create(ctx, provider,
    enclave.WithName(freshName),
    enclave.WithTemplate(sprites.Checkpoint("base", "v1")),
)
if err != nil {
    return err // Reconcile an uncertain outcome using the saved name.
}
defer box.Close()
ref := box.Ref() // Persist this reference for enclave.Open.
```

| Source | What the new workspace uses |
|---|---|
| `sprites.Checkpoint(sourceName, checkpointID)` | A [persistent fork](https://docs.fly.io/sprites/api/2026-12-01/checkpoints/fork-a-sprite-from-a-checkpoint) of a specific Sprites 2 checkpoint |
| `upstash.Snapshot(id)` | An Upstash Box snapshot |
| `munito.Template(name)` | A Munito image template |

A per-call choice overrides `upstash.WithSnapshot` or `munito.WithTemplate`
for that call only. Omitting it keeps the configured defaults. Cloudflare
does not support creating a child from a template. Duplicate choices,
provider mismatches and templates passed to Open fail before dispatch.
A failed selection never falls back to a blank workspace.

Prepare the Sprite and checkpoint once outside Enclave. Keep credentials
and conversation data out of the template. The fork gets the checkpoint's
files and services and the source's current settings, labels and network
policy. It inherits the idle timeout. A nonzero idle override fails locally.
Only Create forks. Open, commands and cleanup use the child's identity.

### Sandbox idle timeout

Set the provider's idle timeout when creating a workspace.

```go
box, err := enclave.Create(ctx, provider,
    enclave.WithName(name),
    enclave.WithSandboxIdleTimeout(20*time.Minute),
)
```

Omit the option or pass zero to keep the provider default. The provider
decides what counts as activity. Sleep can leave storage and costs in place.
Use `Delete` for permanent cleanup. The agent's `Settings.IdleTimeout`
controls worker reuse independently.

| Provider | Behavior |
|---|---|
| Sprites 2 | Suspends or warm-stops after 10 seconds to 24 hours, in whole milliseconds. |
| Cloudflare | Stops the container after 1 millisecond to 6 hours, in whole milliseconds, if the bridge advertises `inactivity`. |
| Upstash and Munito | Keep their defaults. Upstash controls auto-pause by plan. Munito's runtime limit also counts active time. |

Upstash and Munito log one warning and continue with provider defaults.
Sprites checkpoint forks reject nonzero timeouts before dispatch. Invalid durations and request failures return errors.
If configuration fails after creation, retain the returned reference for
recovery. `Open` rejects a nonzero timeout and leaves the workspace unchanged.

### Recovery

A name becomes a Sprite name, Upstash box name, Cloudflare ID or Munito
idempotency key. Never reuse a Sprite name. A failed `Create` can return a
partial reference. Check the provider account before retrying. Closing a
partial handle never deletes the workspace.

Use `errors.As` to inspect `*enclave.Error`. Check `Category()` for the
failure reason. An `"unknown"` outcome means the operation may have taken
effect. Reconcile it before retrying, especially for agent prompts.

After an uncertain Sprite creation, use
`ref, err := sprites.ResolveName(ctx, sprites.New(token), freshName)`
in the original account. Check the error and save the verified reference
before calling `enclave.Open`. A lookup miss never creates a workspace.
A partial handle without an ID cannot delete the child.

For all drivers, the `RetryAfter` field on `*enclave.Error` is an optional timestamp
derived from the HTTP Retry-After header. A missing or invalid hint leaves
it nil. A retry time does not make an unknown outcome safe to replay.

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
with `box.Download(ctx, path, dst)` and `box.Upload(ctx, path, src)`.
Transfers can be partial.

`box.Start` opens a process. Drain stdout and stderr concurrently, close
stdin, wait and close the process. `box.Terminal` merges both streams on
stdout. Read through EOF before calling `Wait`. Closing terminal stdin
disconnects the PTY.

## Agent Sessions

The [Eino worker](cmd/enclave-eino) has its own Go module. The SDK only needs
ACP to run an agent. Build the worker from the repository root using the
Go workspace. Use `arm64` for aarch64.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o enclave-eino ./cmd/enclave-eino
```

For versioned builds, add `-ldflags="-X main.workerVersion=$VERSION"` to
`go build` and verify the SHA-256 checksum after transfer.
Install the binary on the sandbox's PATH. Configure `ENCLAVE_MODEL_URL`,
`ENCLAVE_MODEL_NAME` and, if needed, `ENCLAVE_MODEL_TOKEN` in the worker
environment. Keep secrets out of snapshots. For a different ACP worker,
pass `agent.WithACP(argv...)`.

In your Go application, import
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

Use `agent.WithSettings(agent.Settings{IdleTimeout: time.Minute})` to reuse
a worker between turns. The default starts a fresh worker per turn.
For rotating credentials, set `ModelURL` to an explicit HTTPS endpoint
and `ModelAuth` to an `agent.Credential` with a token callback.
Local tools are disabled by default. Tools you enable with `WithLocalTools`
inherit the sandbox's permissions and can access paths outside the working directory.

`result.Text()` joins the text blocks in order. Use `result.Output` for
attachments and other content. For streaming, pass `onEvent`
after the prompt. Save the reference synchronously at `agent.SessionReady`.
Returning an error at that point prevents dispatch. Cancel a turn through its context.
Closing a session releases the worker connection and leaves the sandbox intact.

`Run` keeps completed turns in memory. To manage history yourself, pass an
empty, non-nil slice for a new conversation or load the saved JSON array.

```go
history := []agent.Message{}
result, err := session.Turn(ctx, agent.Turn{ID: id, Input: blocks, History: history}, onEvent)
if err == nil && result.Complete() {
    history = append(history, result.Messages...)
}
```

Save the updated history once per completed turn and keep retained messages
immutable. Each delta includes the user input. When upgrading from v0.2.0,
change `Turn.History` and `Result.Messages` consumers from `[]*schema.Message`
to `[]agent.Message`. Existing JSON transcripts load
directly. Access `msg.Role`, `msg.Content`, `msg.Parts`, and `msg.ToolCalls` without decoding JSON.
Save whole messages to preserve provider metadata and tool result links.

After a restart, call `enclave.Open(ctx, provider, saved.Sandbox)` followed
by `agent.Open(box, saved, opts...)`. Supply a non-nil transcript on the
first resumed Eino turn and every subsequent turn. An empty slice starts
with no history. See the [agent example](examples/agent/main.go) and
[chat runner](internal/qualification/chatrunner/runner.go).

The agent example uses an existing Sprite with the worker installed.
Export `SPRITES_TOKEN` and pass the saved reference as JSON.

```sh
go run ./examples/agent "$SANDBOX_REF" "Explain this project"
```

## Benchmarks

Run the [SDK benchmarks](cmd/bench) twice from the same directory on the same machine.

```sh
go run ./cmd/bench
go run ./cmd/bench -n
```

[kelindar/bench](https://github.com/kelindar/bench) saves the first run in
`bench.gob`. Use `-n` to compare without overwriting it or `-bench Read`
to select a prefix. The file is local and ignored by Git.

The suite measures SDK and Cloudflare driver overhead with in-memory HTTP
responses, including command output decoding and 4 KiB file transfers.
Agent setup measures session creation and cleanup before the first prompt.
No credentials, network calls to providers or model inference are involved.

## Testing

Run `.github/coverage.sh` from the repository root to test every module with the race detector.
CI requires 95% statement coverage across the workspace and 95% line coverage on changed code.
The [lint configuration](.golangci.yml) applies to changes in all modules.

The masking MC/DC report records whether each condition independently affects a decision.
CI requires 100% for decisions with multiple conditions and reports single-condition checks alongside them.
To check the 100% target locally and inspect the missing cases in `coverage/mcdc.json`, run

```sh
go install github.com/shrydev2020/gomcdc/v2@v2.1.1
.github/mcdc.sh --fail-under-mcdc-masking=100
```

[Provider checks](examples/internal/qualification) run offline by default.
Live tests require explicit opt-in and may incur charges. For example,
export `SPRITES_TOKEN` and run the real worker with a test model in a disposable Sprite.

```sh
ENCLAVE_LIVE=1 go test ./examples/internal/qualification -run '^TestLiveEino$/^Sprites$' -count=1 -v
```

For the opt-in Sprites fork check, set `SPRITES_TOKEN`,
`ENCLAVE_SPRITES_CHECKPOINT_SOURCE`, `ENCLAVE_SPRITES_CHECKPOINT_ID` and
`ENCLAVE_SPRITES_WORKER_ARGV` (a JSON argument array for an installed ACP
worker). This check provisions two billable children and verifies worker
startup, isolation, reopening and cleanup.

```sh
ENCLAVE_LIVE=1 go test ./driver/sprites -run '^TestLiveCheckpoint$' -count=1 -v
```

## Publishing a release

In [Actions → Release](https://github.com/kelindar/enclave/actions/workflows/release.yml), select **Run workflow** on the default branch and enter the next stable version, including the `v` prefix. The workflow tests the workspace, tags the SDK, then updates and tests each driver against the published SDK. It pushes one dependency commit and all driver tags together. The default branch must allow pushes from GitHub Actions.

For example, `v0.2.0` produces an SDK release titled `v0.2.0` and an Upstash release titled `v0.2.0-upstash` with the Go module tag `driver/upstash/v0.2.0`. The SDK stays marked as latest.

If publishing is interrupted, re-run the original workflow run to use the same source commit. Existing tags stay in place and the workflow skips published releases.
