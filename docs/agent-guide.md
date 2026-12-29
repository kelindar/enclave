# Running the Eino worker

Build the worker for the architecture of your sandbox, then install the executable in the prepared provider environment. For the demo, set `ENCLAVE_AGENT_ARGV` to a JSON array containing its installed path and any arguments. The provider sandbox is the security boundary. Filesystem tools and shell commands can access any path permitted to the sandbox process, including paths outside `cwd`. The shell starts in `cwd`, and skills are discovered under `cwd/skills`. Filesystem grep requires `rg` in that environment.

An ACP resource link selects its MCP server using `resourceLink._meta["enclave.dev/mcp-server"]`, whose value is the configured server name. With exactly one MCP server, the name can be omitted. With several servers, explicit selection is required. An authorization or transport error from the selected server is returned immediately.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o enclave-eino ./cmd/enclave-eino
# For ARM64 sandboxes, use GOARCH=arm64.
```

For a long-lived service, set `Config.ProcessIdleTimeout` to retain a healthy ACP process between turns of the same session. Subsequent calls on the same `*agent.Client` with unchanged resolved model/MCP configuration and credentials skip harness launch, ACP initialization and native session reload. Session readiness and turn events still run for each request. The SDK releases the process on idle timeout, credential expiration, configuration changes, disconnection, failure, deletion or client shutdown. Sandbox-wide header replacements require provider-confirmed exit of incompatible processes first. Unconfirmed exits block replacement and prompt dispatch across retries on the same client. Replacement is also rejected while another turn is active. A zero timeout preserves per-turn process startup. Use the same client instance for the chat and call `Close()` during service shutdown. Custom `Launch` callbacks should use stable configuration while reuse is enabled.

### Prepare a worker snapshot

The caller builds, owns and retires snapshots. Enclave runs an installed executable. Production launches need no Go toolchain, upload or build step inside the sandbox.

1. Build on a trusted machine with Go 1.26, a POSIX shell and `shasum`. Run `scripts/build-worker.sh 0.1.0-dev` at the repository root. The script cross-compiles static Linux binaries for amd64 and arm64 and verifies `dist/0.1.0-dev/SHA256SUMS`. Give each published build a unique version and retain its source revision and trusted checksum separately.
2. Create a clean seed in the target account and region. Check `uname -m`. Select amd64 for x86_64 or arm64 for aarch64. Copy the matching binary, verify its SHA-256 against the trusted manifest, then install it as `/usr/local/bin/enclave-eino` with mode 0755. Use a path that the sandbox snapshot preserves. Ensure the runtime user can execute it.
3. Install trusted CA roots for the gateway and provider TLS proxy. Prepare the absolute working directory. The shell uses `/bin/sh` and needs the commands it invokes on `PATH`. Install ripgrep (`rg`) for filesystem grep. Give filesystem tools only the permissions needed. Skills read `<cwd>/skills/<name>/SKILL.md`. These tools share the sandbox's permissions. The live qualification fixture additionally uses `curl`, `env`, `touch` and `test`.
4. Run an ACP initialization smoke test on the seed. Send the following single line on stdin and inspect the reply before closing stdin. Verify `agentInfo.version`, ACP v1 and `_meta["enclave.dev/worker"]` major 1 with `turn_id` and `tool_events` true.

```json
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}
```

5. Stop the worker. Keep credentials, gateway bindings, user files, logs, history and service environment variables out of the seed. Check for account-wide header defaults. Create an [Upstash snapshot](https://upstash.com/docs/box/overall/snapshots) with `CreateSnapshot`, save its ID and version, then verify a disposable restore before retiring the seed. Delete the disposable box and seed while retaining the snapshot according to the provider lifecycle. Repeat the smoke test on each target architecture. Roll back by selecting a known compatible snapshot if initialization fails.
6. Before each restore, persist the provider, account, region and a fresh never-reused box name. In `Config.Provision`, map `opts.RequestID` to the native name as in the [demo](../examples/agent/main.go). Pass the external headers, explicit network policy and desired lifecycle options on every restore. For example, with a configured Upstash client `boxes`, snapshot ID `seed` and hostname `host` use the following callback.

```go
config.Provision = func(ctx context.Context, opts sandbox.CreateOptions,
    headers map[string]map[string]string,
) (sandbox.SandboxRef, error) {
    return boxes.CreateFromSnapshot(ctx, seed, upstash.RestoreOptions{
        Name: opts.RequestID, AttachHeaders: headers,
        NetworkPolicy: &upstash.NetworkPolicy{
            Mode: "custom", AllowedDomains: []string{host},
        },
    })
}
```

For the demo, set `ENCLAVE_UPSTASH_SNAPSHOT_ID` and `ENCLAVE_AGENT_ARGV=["/usr/local/bin/enclave-eino"]`. Configure `ENCLAVE_AGENT_MODEL`, `ENCLAVE_AGENT_MODEL_URL` and `ENCLAVE_AGENT_MCP_URL`. For one external bearer on both paths, set `ENCLAVE_AGENT_OUTBOUND_URL` to the HTTPS origin, plus `ENCLAVE_AGENT_OUTBOUND_TOKEN` and `ENCLAVE_AGENT_OUTBOUND_EXPIRES_AT`. Leave the model and MCP token variables empty. Run `go run ./examples/agent -provider upstash -session-file chat.json -chat`. Use a different session file per account and conversation. The demo uses provider network defaults. Apply an explicit policy in production.

A missing restore response leaves creation uncertain. Use `ResolveName` in the original account and region with the exact saved name. Preserve the pending record on absence, ambiguity or provider errors. On a match, persist the immutable ID. A recovered box alone gives no evidence of prompt execution. Only delete a confirmed resource. If deletion loses its response, check status by ID before clearing the record.

### Interactive sandbox chat

From the repository root, set `SPRITES_TOKEN` in `.env` and configure an OpenAI-compatible Chat Completions endpoint reachable from the sandbox. Supply the model name and base URL, plus a token and its actual RFC3339 expiry when the endpoint requires authentication.

```sh
ENCLAVE_AGENT_MODEL=your-model
ENCLAVE_AGENT_MODEL_URL=https://your-gateway.example/v1
ENCLAVE_AGENT_MODEL_TOKEN=your-token
ENCLAVE_AGENT_MODEL_EXPIRES_AT=2030-01-01T00:00:00Z
```

Start the [interactive demo](../examples/agent/main.go) with `go run ./examples/agent -chat -provider sprites`. Each line sends one turn. The first message creates the sandbox. Follow-ups reuse its session and send the saved conversation history.

```text
You> Remember that our project is named Juniper.
You> What did we call the project?
You> /exit
```

Each launch starts a fresh conversation in memory. Without a session file, the demo deletes its disposable sandbox on normal exit. Use a session file for durable recovery. To keep a chat, add `-session-file chat.json` from the first invocation and reuse that path to resume. The saved sandbox can stay billable until you delete it. Each turn has a ten-minute timeout. Time spent typing between turns is unlimited.

With `ENCLAVE_AGENT_ARGV` empty, interactive mode builds the Eino worker locally and uploads it once per invocation on first launch. This requires Go locally and a Linux amd64 or arm64 sandbox with `sh`, `gzip`, and standard Unix utilities. Set `ENCLAVE_AGENT_ARGV=["enclave-eino"]` to use an installed worker. MCP and local tools are optional.

### Batch prompts

Run the [agent example](../examples/agent/main.go) with the preinstalled Eino worker and your configured model and MCP endpoints. The example reads `.env`. With `-session-file`, it records the recovery input before provisioning, saves the sandbox as soon as creation is confirmed, saves the session before dispatch and updates history after each turn.

```sh
# ENCLAVE_AGENT_ARGV must name the remote executable and optional arguments.
go run ./examples/agent -provider sprites -session-file chat.json 'Explain this project' 'Summarize your previous answer'
go run ./examples/agent -provider sprites -session-file chat.json 'Continue the saved chat'
go run ./examples/agent -provider sprites -session-file chat.json -delete
```

Run multiple prompt arguments in one invocation to exercise warm process reuse. `-idle-timeout=0` selects cold continuation; `-cancel-after=2s` requests cancellation on the last turn, and `-delete-after` deletes the sandbox only if at least one turn ran and every turn completed and was saved successfully. A failed delete keeps the session file. Optional `ENCLAVE_AGENT_NEXT_MODEL_*`, `ENCLAVE_AGENT_NEXT_MCP_*`, and `ENCLAVE_AGENT_NEXT_OUTBOUND_*` credentials take effect on the third prompt. `ENCLAVE_AGENT_OUTBOUND_*` selects provider-controlled external injection; Cloudflare supports replacement with confirmed retirement, while Upstash preserves its creation-time binding.

Run `go test -v ./examples/agent -run TestAgentDemo` to verify that the demo passes caller-owned history, replacement credentials and session references across turns, persists its state, and requests cancellation. The SDK and live Eino tests cover ACP transport, credential rotation and process reuse.

Run `go test -v ./cmd/enclave-eino -run TestWorkerProcess` for the real ACP worker subprocess with local mock inference and MCP gateways. It exercises streaming, MCP tool calls, text and image attachments, ordered structured history, cold continuation, cancellation and an unauthorized model response. This test needs loopback HTTP access and uses fixture tokens only.

Export your provider credentials and run `ENCLAVE_LIVE=1 go test ./agent -run '^TestLiveEino$' -v` to run the actual Eino worker in disposable provider sandboxes using authenticated HTTPS fixtures hosted in the sandbox itself. The test installs its own architecture-matched binaries, verifies warm reuse, caller history and cold continuation with rotated credentials, and deletes the test sandboxes. No model or external MCP account is needed. Current [live qualification results](coverage.md#live-eino-qualification--2026-12-24-utc) cover Upstash and Sprites.

The `-session-file` flag chooses the local reference and history file. Only complete turns enter `History`. Cancelled, truncated or failed turns with returned messages are retained in `Interrupted` for inspection and excluded from subsequent prompts. A saved file from an older example with a trailing unfinished tool group is reconciled on continuation. `-cwd` selects the remote working directory. Keep the same provider, worker and working directory for continuation. `-delete` explicitly destroys the saved sandbox. If you configure a model token or MCP token, its corresponding `EXPIRES_AT` value must be an absolute RFC3339 timestamp. Reuse valid tokens or supply a replacement on a later invocation. A caller-provided `CredentialSource` can perform the equivalent check without regenerating credentials on each turn.

For external injection, Upstash accepts `CreateWithHeaders` during provisioning, while an updated Cloudflare bridge optionally supports `CreateWithHeaders` and `UpdateHeaders`. Upstash headers cannot be updated on the same box. Omit `Request.Outbound` to preserve existing bindings when no new external credentials are provided; use an explicit empty slice to clear them through a capable provider. Explicit credential delivery requires a source, even when resuming a session. Omitting authentication allows preconfigured bindings to remain in use. Enclave rechecks supplied credential expiry immediately before dispatch. Internal credentials are visible to code in the sandbox; select this delivery explicitly. Enclave does not automatically replay an unknown agent turn or refresh credentials in the middle of one.

See the [remote agent specification](remote-agents.md), [implementation plan](remote-agents-execution-plan.md) and [verification matrix](coverage.md#remote-agent-coverage). The live fixture checks establish Eino execution and session continuation on Upstash and Sprites. Production model/MCP gateway integration and live Cloudflare/Munito coverage remain qualification gates.

## Recovery after an interrupted create

Use a separate private session file for each chat and run one writer at a time. The file contains conversation content. Keep it out of source control. Without a file, retain the recovery input printed on stderr.

If creation was interrupted, rerun with the same provider, account and session file. The demo checks Sprites or Upstash by name, Cloudflare by ID and Munito by a unique `enclave_request_id` metadata value. Munito also receives the same value as its idempotency key. Recovery only reads provider state. The demo stops after recovery without replaying the prompt or deleting the sandbox. If the lookup is inconclusive, keep the file and check the account before starting another chat. When only a sandbox exists, verify its identity and run the demo with `-delete` and the same file to clean it up.

## Pre-release API changes

- Use `agent.EinoLaunch(command)` for an installed worker. Custom launch functions now use `agent.Launch{Start: fn}`. An optional `Validate` function runs before credentials or provisioning. Set `Eino: true` and use `agent.ModelConfig.ValidateEino` for a custom Eino installer. Older workers without Eino wire metadata must be rebuilt. An empty model uses worker settings. Otherwise supply a name and HTTP(S) endpoint. Credential delivery requires HTTPS.
- Clear `Request.Create` on continuation. Combine history only when `Run` succeeded and the stop reason permits it. For example, with the caller's existing history and the returned result:

```go
if err == nil && result.Complete() {
    next := append(history, result.Messages...)
    if err := agent.ValidateHistory(next); err != nil {
        return err
    }
    history = next
}
```

- `Cancel` requests cancellation and returns immediately. Code that previously waited for confirmation should call `CancelAndWait` outside the callback. Inside a synchronous handler you can stop before dispatch with the following pattern. Inspect the eventual `Run` error and stop reason.

```go
if event.Type == agent.SessionReady && shouldStop {
    return client.Cancel(ctx, *event.Session)
}
```

- `DeleteSandbox` returns `sandbox.ErrConflict` if this client is already deleting the sandbox or running a turn there. Coordinate other clients separately. Closing a client leaves the sandbox intact.
- Replace Sprites `Chmod` and `Chown` with `ChmodFile` and `ChownFile`. The options variants are unchanged.
