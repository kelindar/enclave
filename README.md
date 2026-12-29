# Enclave

Enclave is a Go SDK for running commands, transferring files and running ACP agents in remote Linux sandboxes. The same `sandbox.Provider` interface works with Sprites, Upstash, Munito and Cloudflare.

**Preview.** All four adapters have local tests. Live Eino fixtures previously passed on Sprites and Upstash. Cloudflare, Munito and production model/MCP integration remain experimental. See the [qualification record](docs/coverage.md) and [migration notes](docs/agent-guide.md#pre-release-api-changes).

## Run a command

Use Go 1.26 or newer. In a new directory, initialize a module and install the Sprites adapter. The root package is named `sandbox`.

```sh
go mod init example.com/hello
go get github.com/kelindar/enclave/sprites
```

Save this as `main.go`, export `SPRITES_TOKEN` and run `go run .`. This creates a billable Sprite, prints its Linux kernel version and attempts to delete it even if execution fails.

```go
package main

import (
    "context"
    "errors"
    "fmt"
    "log"
    "os"
    "time"

    sandbox "github.com/kelindar/enclave"
    "github.com/kelindar/enclave/sprites"
)

func main() {
    if err := run(); err != nil {
        log.Fatal(err)
    }
}

func run() (err error) {
    client, err := sprites.New(sprites.Config{Token: os.Getenv("SPRITES_TOKEN")})
    if err != nil {
        return err
    }
    name, err := sprites.NewName("hello")
    if err != nil {
        return err
    }
    log.Printf("Sprite recovery name %s", name)
    ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
    defer cancel()
    box, err := sandbox.New(ctx, client, sandbox.CreateOptions{RequestID: name})
    if err != nil {
        return err
    }
    defer func() {
        cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
        defer stop()
        err = errors.Join(err, box.Delete(cleanup))
    }()

    out, err := box.Run(ctx, "uname -sr")
    if err != nil {
        return err
    }
    fmt.Print(string(out))
    return nil
}
```

Save `box.Ref()` to reconnect with `sandbox.Open(ctx, client, ref)`. Opening checks status and leaves stopped workspaces stopped. The handle owns no local resources. Use `Delete` only when you intend to destroy the workspace. A failed creation can return a partial reference for recovery. Reconcile an uncertain outcome before retrying or deleting.

`box.Run` and `box.Stream` execute trusted scripts through `sh -c`. Both report nonzero and unknown exit status as errors. Run returns captured stdout and reports truncation with `io.ErrShortBuffer`. Pass untrusted arguments separately with `box.Exec(ctx, sandbox.Command{Argv: args})`. Use `box.Read(ctx, path)` and `box.Write(ctx, path, data)` for small files.

## Providers and examples

From the repository root, fill in the root `.env` using `.env.example` and plain `KEY=value` entries. All examples load it from the module root, and exported variables take precedence. Each command below creates one disposable sandbox, prints its JSON reference, and attempts cleanup on exit. Provisioning may incur charges.

| Provider | Run | Environment | Method examples |
|---|---|---|---|
| Munito | `go run ./examples/munito` | `MUNITO_API_KEY`, optional `MUNITO_ENDPOINT` | [Munito](examples/munito/demo_main_test.go) |
| Cloudflare | `go run ./examples/cloudflare` | `ENCLAVE_CLOUDFLARE_URL`, `ENCLAVE_CLOUDFLARE_TOKEN` | [Cloudflare](examples/cloudflare/demo_main_test.go) |
| Upstash | `go run ./examples/upstash` | `UPSTASH_BOX_API_KEY`, optional `UPSTASH_BOX_BASE_URL` | [Upstash](examples/upstash/demo_main_test.go) |
| Fly.io Sprites | `go run ./examples/sprites` | `SPRITES_TOKEN` | [Sprites](examples/sprites/demo_main_test.go) |

Cloudflare requires a deployed bridge. The [conformance Worker](cloudflare/testdata/worker/README.md) implements the quick-start routes in the [draft protocol](docs/cloudflare-bridge.md).

[Run Go pull request tests on each provider](docs/pull-requests.md).

## Commands and files

`Exec` runs an argument list directly. Pass `sh -c` explicitly for shell syntax. Use `ExecStream` to write stdout and stderr to separate `io.Writer` values. For bidirectional input, use `OpenProcess`, drain both output streams concurrently, close stdin to signal EOF, then call `Wait` and `Close`.

`WriteFile` reads from an `io.Reader` and `ReadFile` writes to an `io.Writer`. See the [binary file round trip](examples/internal/demo/run_example.go).

All four clients implement `sandbox.Streamer` and `sandbox.ProcessOpener`. Sprites, Upstash and Cloudflare also support interactive terminals. See [provider capabilities and release gates](docs/coverage.md) for bridge requirements and live coverage.

## Remote agents

[Install the Eino worker in a caller-owned snapshot](docs/agent-guide.md#prepare-a-worker-snapshot) before provisioning. The Linux worker needs trusted CA roots and a writable working directory. Shell tools need `/bin/sh`, filesystem grep needs `rg`, and skills need `skills/<name>/SKILL.md` under the working directory.

For shared model and MCP authentication, use one external `Request.Outbound` binding on a trusted HTTPS host. Leave both endpoint credentials empty. Omit the binding on Upstash continuation and check its expiry in your application. A replacement on an existing box returns `agent.ErrRecreationRequired` before prompt dispatch. [External snapshot qualification](docs/coverage.md#upstash-integration-gate) remains blocked.

Set `Request.TurnID` to correlate events, local tool timings and gateway requests. The [turn contract](docs/remote-agents.md#turn-correlation-and-recovery) explains how to handle interruptions and unknown outcomes.

`agent.New` accepts any `agent.Provider` (a sandbox provider with `OpenProcess`). This example starts a session in an existing sandbox with an installed Eino worker. It assumes a configured `model`, an absolute working directory and a callback that saves the session before prompt dispatch.

```go
func review(ctx context.Context, provider agent.Provider, ref sandbox.SandboxRef,
    model agent.ModelConfig, persistSession func(agent.SessionRef) error,
) (agent.Result, error) {
    client, err := agent.New(provider, agent.Config{
        Cwd: "/workspace",
        Launch: agent.EinoLaunch(sandbox.Command{Argv: []string{"enclave-eino"}}),
    })
    if err != nil {
        return agent.Result{}, err
    }
    defer client.Close()

    session := client.NewSession(ref)
    req := agent.Text("Explain this project")
    req.Model = model
    req.Settings.LocalTools = []string{"filesystem"}
    return session.Run(ctx, req, func(event agent.Event) error {
        if event.Type == agent.SessionReady {
            return persistSession(*event.Session)
        }
        return nil
    })
}
```

Import `github.com/kelindar/enclave/agent`. The sandbox sets the filesystem boundary. Tools can access paths outside the working directory.

For a long-lived chat, keep the client and session across turns. Call `session.Run` again with fresh input and the complete Eino history in `req.History`. After restart, use `session, err := client.OpenSession(savedRef)`. The next turn resumes the session. For ACP attachments set `req.Input` directly. Keep using `client.Run` for combined provisioning and execution.

- **Create** with `client.Run` by omitting both `Sandbox` and `Session` and supplying `Create` options. If setup fails before `SessionReady`, check `result.Session.Sandbox` for a billable resource. Save any known reference for recovery or cleanup. For a confirmed disposable creation, use a fresh bounded cleanup context with `client.DeleteSandbox(cleanup, result.Session.Sandbox)` even if worker setup failed. Reconcile an unknown creation before deleting anything.
- **Continue** a raw `client.Run` request with `Session: &result.Session` and omit both `Sandbox` and `Create`. Send your full history every turn. When `err == nil && result.Complete()`, append the returned messages (including the user input) once and call `agent.ValidateHistory` on the combined transcript before saving it. Cancelled and truncated turns can return a nil error. Keep their messages separate.
- **Cancel** with `client.Cancel(ctx, session)` inside callbacks. Use `CancelAndWait` outside callbacks when confirmation is required.
- **Close** releases idle workers. `client.DeleteSandbox(ctx, ref)` destroys all sessions and files in the sandbox, including a sandbox you supplied.

See the [worker setup and chat guide](docs/agent-guide.md), [runnable agent example](examples/agent/main.go) and [session contract](docs/remote-agents.md).

## Recovery and errors

Save the `SandboxRef` in your session record. It contains the provider, resource ID, and name when supplied. Any service instance can use it with a client configured for the owning account. Use `Status` to look up the sandbox before deciding whether to resume, restore, or submit new work.

| Provider | Recover if create returns an unknown outcome |
|---|---|
| Munito | Persist `RequestID` as the idempotency key before creation. Reuse it for the same request within the provider's idempotency window. |
| Cloudflare | Persist a unique `RequestID`. It is the sandbox ID, which you can check with `Status`. The bridge rejects reuse of a deleted ID. |
| Upstash | Leave `RequestID` empty. Persist a fresh `upstash.CreateOptions.Name` before `CreateWithOptions`. For agents, use [Config.Provision](examples/agent/main.go) to pass the name and outbound headers. Check it with `ResolveName`. The shared create request has no native idempotency key. |
| Sprites | Persist a fresh `sprites.NewName("hello")` result as `RequestID`. Check it with `ResolveName`. Names must never be reused. The API routes mutations by name, so an ID lookup cannot rule out replacement between lookup and mutation. |

Foreground execution captures at most 1 MiB per stream. A nonzero exit code is a result. An absent exit code means the adapter did not observe one. A failed stream can leave partial output, and a failed file write can leave a partial or overwritten file. Closing a local stream only confirms remote termination when the provider says so.

Use `errors.Is` to check the error category and `errors.As` to inspect `sandbox.Error.Outcome`. `NotDispatched` means the adapter rejected the request locally. `Rejected` means the provider declined it. `Unknown` means the provider may have acted. Reconcile that outcome before retrying a mutation, and do not replay an unknown command automatically. `Confirmed` can accompany incomplete output from a known operation. See the [recovery guarantees](docs/coverage.md#recovery-guarantees) for each provider.

## Verification

`go test ./...` runs the local suite, compiles the method examples, and checks that they cover the exported client methods. The reference snippets need provider credentials and resource setup to run live. The opt-in conformance tests use `ENCLAVE_LIVE=1` and the environment variables above. Use a dedicated test account or namespace. See [coverage and release gates](docs/coverage.md) for verified behavior and provider gaps.
