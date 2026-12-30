# Sandbox coverage and release gates

> This record uses internal adapter and worker names. See the [public SDK migration guide](api.md) for application code.

## Sprites live qualification — 2026-12-29 UTC

**Passed.** Five disposable Sprites were created. All five cleanup paths returned successfully. The two lifecycle checks verified command execution, binary file transfer and repeated deletion. Separate checks passed for bidirectional processes and live process reattachment.

The fifth Sprite ran the current Eino worker with sandbox-local HTTPS model and MCP fixtures. All three turns returned the expected tool result. Turn one took 1.26 s, warm reuse took 270 ms, and cold continuation with caller history and rotated fixture credentials took 1.27 s. Two worker launches were observed. A continuation after deletion returned `sandbox.ErrNotFound`.

The test uploaded a worker built from source and used internal fixture tokens. External credential isolation, Fly Connectors, caller-owned snapshots and production gateways remain unverified.

```sh
ENCLAVE_LIVE=1 go test -count=1 -v github.com/kelindar/enclave/driver/sprites/internal/sprites -run '^TestLive(Process|ProcessAttachment)?$'
ENCLAVE_LIVE=1 go test -count=1 -v ./internal/agent -run '^TestLiveEino$/^Sprites$'
```

## Upstash integration gate

**Blocked in the December 28–29 qualification run.** The configured Upstash account rejected the five creation attempts across `TestLiveCore` (two), `TestLiveProcess`, `TestLiveRestore` and `TestLiveEino/Upstash`. The service required a paid plan. No boxes were created and no snapshot was modified. Earlier live results below used different fixtures and do not qualify this release.

Local evidence on 2026-12-29 UTC comes from the uncommitted SDK working tree (source fingerprint `45d50c9636dfe4454b8525e150a40d7d9118827bd5ef21cca8f2b70a828add09` using the [release candidate method](#release-candidate-checks)), Go 1.26.4 on macOS arm64, worker build `0.1.0-dev`, ACP 1 and Eino wire 1. Both `go test -count=1 ./...` and `go test -race -count=1 ./...` passed with live tests disabled, including example compilation. `go vet ./...` and `go mod tidy -diff` passed.

| Case | Evidence |
|---|---|
| Same-host bearer, conflicts, omitted immutable credentials, deadline across readiness, explicit recreation and mutable process retirement | Passed local provider fixtures. Real host injection, account defaults, expiry during execution and absence from sandbox processes and logs remain unverified. |
| Edited warm, cold and recreated history, attachment references, tool order, same-session conflict and isolated cancellation with an incomplete tool group | Passed SDK fixtures. Actual worker subprocess verified HTTP model and MCP correlation, attachment reads and ordinary streaming. Live continuity remains unverified. |
| Local shell, filesystem and skills events | Passed subprocess checks and overlapping handler cancellation tests. No guarantee of terminal delivery after transport loss. |
| Disconnect after counted MCP call | Passed combined local SDK and worker check. One effect, unknown outcome, no replay. No exact turn lookup. |
| Lost snapshot restore and cleanup responses | Passed local HTTP and demo journal fixtures, including delayed visibility, unavailable provider and identity mismatch. Real orphan reconciliation and disposal remain unverified. |
| Generic compatibility and Linux artifacts | Passed local handshake and incompatible worker rejection. Both static Linux binaries built and checksums verified. Neither Linux architecture was started here. The local container daemon was unavailable. |

[Upstash attached headers](https://upstash.com/docs/box/overall/attach-headers) apply at provisioning. This adapter has no in-place update. [Fly Connectors](https://fly.io/connectors/) offer a custom gateway route worth qualifying for Sprites. Direct host injection, token replacement and MCP streaming via that gateway are unverified and unsupported by the adapter. [Munito secrets](https://docs.munito.ai/sandboxes/secrets) expose values through the sandbox environment and cannot meet this isolation requirement. The Cloudflare bridge supports replacement in fixtures only. Per-tool timeouts, live renewal, suspended approvals and warm MCP capability refresh remain deferred.

The local `dist/0.1.0-dev/SHA256SUMS` manifest records SHA-256 hashes for amd64 (`687cbb516bedae11851262ce1076428c4358a005a827f97dbda20d55aae6ad43`) and arm64 (`3b33186bb405372d21b9d4af323a1367076644891be472e2b57eba58bd30dfff`). These are unpublished development builds.

### Rerun the billable checks

Use an isolated paid test account, no global header defaults and a [clean worker snapshot](agent-guide.md#prepare-a-worker-snapshot). Export `UPSTASH_BOX_API_KEY`, the matching regional `UPSTASH_BOX_BASE_URL` if needed and `ENCLAVE_UPSTASH_SNAPSHOT_ID`. Configure two dedicated HTTPS hosts on port 443 with no request logging. Forward both to the test's `127.0.0.1:18791`, preserving Host, authorization, turn headers, streaming and cancellation. Set `ENCLAVE_FIXTURE_HOST` and `ENCLAVE_PROBE_HOST` to their bare, distinct hostnames. The test generates disposable markers internally and checks the bearer before forwarding to deterministic model and MCP handlers. It never returns the bearer. The unrelated probe must receive none.

```sh
ENCLAVE_LIVE=1 go test -count=1 -timeout 12m -v ./internal/agent -run '^TestLiveUpstashSnapshot$'
ENCLAVE_LIVE=1 ENCLAVE_TEST_LOST_RESTORE=1 go test -count=1 -v github.com/kelindar/enclave/driver/upstash/internal/upstash -run '^TestLiveLostRestore$'
```

Both tests are **unrun**. The first must show two restores with distinct credentials, warm and cold continuation, cancellation, simulated rejection, recreation, a lost tool result and verified deletion. The second intentionally drops one restore response and checks the recovered identity against a separate cleanup guard. Preserve the seed. Record actual region, worker hash, per-case evidence and cleanup. If an ID is missing, reconcile the logged fresh name in the same account before any further provisioning. Review gateway and provider logging separately. A simulated 401 does not prove real token expiry.

## Provider coverage

The SDK targets published provider interfaces reviewed in December 2026. The initial baselines are Munito Sandboxes API v1 (preview), Upstash Box API v2 as used by its TypeScript SDK at [6252d0e](https://github.com/upstash/box/tree/6252d0e), the Sprites API v1 with the Go SDK pinned to [v0.2.3](https://github.com/superfly/sprites-go/releases/tag/v0.2.3) for listing, and Cloudflare's current Durable Object Container API. The Cloudflare client uses draft bridge version 1 for matching fixtures. Record exact tested versions alongside live evidence before release.

| Provider | Operation and Go entry point | Classification | Implementation | Verification |
|---|---|---|---|---|
| All | `Create`, `Status`, `Delete` | Unified, provisional | Native provider calls or bridge | Fixture coverage; live pending |
| All | `Exec`, `ExecStream` | Unified, provisional | Native provider transport or bridge | Fixture coverage; live pending |
| All | `ReadFile`, `WriteFile` | Unified, provisional | Adapter file transfer | Binary live checks pending |
| Cloudflare, Upstash, Sprites | `OpenTerminal` | Unified, optional | Native WebSocket or bridge | Live pending |
| Cloudflare, Sprites | `AttachTerminal` | Unified, optional | Surviving native session or bridge terminal | Live pending |
| Munito | `StartCommand`, `GetCommand`, `ListCommands`, `SignalCommand`, `DeleteCommand` | Provider-specific except shared start capability | Native command API | Fixture coverage for selected methods; live pending |
| Munito | `Pause`, `Resume`, `Fork`, `SetTimeout` | Provider-specific | Native lifecycle API | Live pending |
| Munito | `ListSandboxes`, `GetSandbox`, file management, ports, SSH, private networks, templates, GPU options | Provider-specific | Native sandbox API | Selected request fixtures; live pending |
| Munito | Standalone filesystem snapshot object | Missing | No matching native operation | Published API review |
| Cloudflare | `Start`, `Stop`, `Snapshot`, `Restore` | Provider-specific | Draft bridge controls | Bridge live audit pending |
| Cloudflare | `OpenTerminal`, `AttachTerminal` | Provider-specific | Draft bridge WebSocket | Bridge live audit pending |
| Cloudflare | `StartCommand`, `CommandStatus`, `ReadCommandOutput`, `CancelCommand` | Provider-specific except shared start capability | Draft bridge controls | Bridge live audit pending |
| Cloudflare | `Stat`, `Lstat`, `ReadDirectory`, `Mkdir`, `Rename`, `Remove` | Provider-specific | Draft bridge file controls | Bridge live audit pending |
| Cloudflare | `Mount`, `InspectMount`, `Unmount`, `BackupDirectory`, `RestoreDirectory`, `DeleteBackup` | Provider-specific | Draft bridge controls with operator-configured storage | Bridge live audit pending |
| Cloudflare | `PreviewURL`, `SetInactivityTimeout`, `StartWithOptions` network profile | Provider-specific | Draft bridge controls; preview route and network profile configured by the operator | Preview discovery fixture; bridge live audit pending |
| Cloudflare | Raw TCP forwarding, container monitoring, and remaining network modes | Provider-specific | Coverage incomplete | Unverified |
| Cloudflare | Native snapshot listing or live process recovery from snapshot | Missing | No matching native operation | Published API review |
| Upstash | `Pause`, `Resume`, `CreateSnapshot`, `ListSnapshots`, `DeleteSnapshot`, `CreateFromSnapshot` | Provider-specific | Native lifecycle API | Live pending, including first-command egress after restore |
| Upstash | `ListBoxes`, `ResolveName` | Provider-specific | Native lookup; named provisioning can be reconciled without retrying create | Lost create fixture; live pending |
| Upstash | `OpenTerminal`, `UpdateNetworkPolicy`, file management, preview lifecycle | Provider-specific | Native APIs | Parser and selected fixture checks; live pending |
| Upstash | `WriteFile`, `ReadFile`, `WriteBase64File`, `ReadBase64File` | Unified streaming plus provider-specific buffered JSON file operations | Native multipart upload and raw download for the shared methods | Binary fixtures pass; live multipart acceptance pending |
| Upstash | Git, command schedules, browser tabs, screenshots, and debugger connection URLs | Test builds only | Native APIs | Offline request fixtures and compile-checked examples |
| Upstash | Reattach after a live-shell disconnect | Missing | Connection-owned live shell | Published SDK review |
| Sprites | `ListCheckpoints`, `CreateCheckpoint`, `RestoreCheckpoint` | Provider-specific | Native checkpoint API | [Live walkthrough](../driver/sprites/internal/qualification/demo_main.go) passed on 2026-12-12, including file contents after restore |
| Sprites | `GetCheckpoint` | Provider-specific | Native checkpoint API | Live pending |
| Sprites | `ListSessions`, `KillSession` | Provider-specific | Native exec session API | Live pending |
| Sprites | `ListSprites` | Provider-specific | Official Go SDK through an adapter-owned HTTP client copy | Pagination and transport fixture; live pending |
| Sprites | `ListFiles`, `StatFile`, `DeleteFile`, `RenameFile`, `CopyFile`, `ChmodFile`, `ChownFile` | Provider-specific | Native file APIs | Live pending |
| Sprites | Network, privilege and resource policies; Services CRUD, control, and logs | Provider-specific | Native APIs | Live pending |
| Sprites | `GetURL`, `Update` | Provider-specific | Native management API; public access is explicit | Request fixture; live pending |
| Sprites | Filesystem watches and TCP proxy | Provider-specific | Coverage incomplete | Unverified |
| Sprites | Memory recovery after sleep | Missing | Disk wake only | Published API review |
| All | Provider-managed agent runs, model gateway and account administration | Deferred | Application-owned authorization/gateway | ACP client is independent of managed provider agents |

## Remote agent coverage

The ACP implementation uses `github.com/coder/acp-go-sdk` v0.20.0 (stable ACP v1). Munito's SSH path uses `golang.org/x/crypto` v0.57.0. The table distinguishes the shared remote fixture from a real inference-capable harness. Live results below were obtained on 2026-12-22 using disposable resources and the configured account credentials.

| Provider | Process transport | Two-turn remote ACP fixture | Credentials | Outstanding qualification |
| --- | --- | --- | --- | --- |
| Upstash | Live pass, non-TTY WebSocket, multiple writes, EOF, stderr and exit code | Live pass, reload after explicit pause, same native session and deletion; Eino warm/cold continuation with fixtures | Remote Eino HTTPS fixtures verified replaced MCP and model credentials. Live HTTPS echo verified native attached headers, immutable after create. | Production model/MCP gateways |
| Sprites | Live pass, non-TTY WebSocket and raw process attachment | Live pass across separate SDK clients, same native session and deletion; Eino warm/cold continuation with fixtures | Remote Eino HTTPS fixtures verified replaced MCP and model credentials | Production model/MCP gateways, cold-sleep continuation, external injection unavailable |
| Cloudflare | Client and Worker fixture implemented, Worker bundle dry-run passes | Unverified live, no configured bridge credentials | Optional Worker `outbound_headers` capability with create/update, Go wire and Node host/redirect policy tests | Deploy/test bridge, trusted egress injection and durable stopped-container recovery |
| Munito | Non-PTY SSH implemented using provider-minted access and fixed host-key verification, local SSH fixture passed | Unverified live, no configured account key | Internal credential configuration supported by launch path | Live SSH authentication, raw transport and continuation |

The Sprites live tests used the provider's default API selection. Raw attachment is separate from recovery of a pending ACP JSON-RPC request. The shared agent client returns unknown outcomes rather than replaying or claiming transparent active-turn recovery. Upstash live process sessions are connection-owned. Cloudflare's test bridge destroys idle container state and needs a persistence strategy for continuation after stop.

The deterministic local ACP tests cover session readiness, resume/load and history replay suppression, ordered updates, permission/cancellation infrastructure, unknown prompt failures, no automatic replay, expirable MCP credential reuse/replacement and configured endpoint authentication. Regression checks on 2026-12-23 passed for credentials expiring during session-ready handling, blocked cancellation writes, explicit header removal, missing or mismatched credential configuration, launcher error classification, fragmented tokens, preservation of unmatched token prefixes across event types, missing external sources on existing sessions, and permission event sanitization. The full race suite and Worker outbound policy tests passed; live provider qualification was not repeated. The earlier transport-only fixture was consolidated into the Eino live fixture, which verifies model and MCP authentication, history, and process continuation.

Warm process reuse is covered by local ACP fixtures across completed turns, credential changes, credential expiry, disconnect, cancellation, failed prompts, idle timeout, deletion and client shutdown. Regression fixtures verify immediate disconnect eviction, shutdown overlap, sandbox-wide replacement ordering and active sibling rejection. Confirmed nonzero exits permit replacement; unknown exit, missing exit code, disconnection, prior eviction and shutdown timeout prevent header updates and additional prompts across retries. Late confirmed exit clears the outstanding retirement record. Cloudflare raw-process, terminal and attach upgrades share handshake classification, including 409 state and stale responses. Redaction tests exercise interleaved text fragments, unmatched prefixes and permission boundaries. The fixture asserts a second unchanged turn opens no process, performs no ACP initialization or native session reload, and receives independent turn events. The opt-in live agent fixture now includes a warm turn before its fresh-client and credential-rotation check. Live reuse and provider-specific latency improvements remain unverified. The runnable agent demo loop was verified locally with four turns, including warm reuse, credential rotation, cancellation, durable reference persistence and deletion. The shared raw process demo passed against a real local subprocess.

The Upstash live external-header check uses a caller-selected HTTPS echo endpoint (`ENCLAVE_HEADER_ECHO_URL`) and a disposable marker, with no real connector credentials. Run it with `ENCLAVE_LIVE=1 go test github.com/kelindar/enclave/driver/upstash/internal/upstash -run '^TestLiveAttachedHeaders$' -v`. The Sprites raw attachment check is `ENCLAVE_LIVE=1 go test github.com/kelindar/enclave/driver/sprites/internal/sprites -run '^TestLiveProcessAttachment$' -v`.

### Eino worker migration evidence

The deterministic `TestWorkerProcess` starts the actual Eino ACP worker code in a subprocess and uses OpenAI-compatible and MCP HTTP fixtures. It verifies separate response chunks, an authenticated MCP tool invocation, ordered assistant/tool/user message delta, caller history after cold resume, text and image attachment resources, blocked-inference cancellation, and a 401 returned as an ACP authentication error without replay. Client regressions verify warm history replacement, cold resume, structured-message credential redaction, missing result metadata and unsupported capability rejection. Local middleware tests verify independent filesystem and shell registration, actual file writing and streaming shell output, and skill discovery.

The Linux amd64 and arm64 worker builds and local executable ACP initialization pass. Production-gateway qualification requires a prepared sandbox with the worker binary, model and MCP gateways, scoped expirable credentials and an expected tool result. Chat runner integration and production-gateway qualification remain pending. Eino is the sole built-in worker. Deterministic live provider results are recorded below.

Verification for the migration passed on 2026-12-23 UTC with loopback access enabled for the subprocess fixture. `go test ./...` reported 181 passing test and subtest outcomes, 17 skipped outcomes (including opt-in live tests), and zero failures. The full `go test -race -coverprofile=/tmp/enclave-eino.cover ./...` and `go vet ./...` passed. Statement coverage was 59.4% repository-wide, 77.7% for `agent`, and 73.8% for `cmd/enclave-eino`. Both Cloudflare Worker outbound policy tests passed. The test-name/layout audit reports pre-existing repository findings, with no new pairing or naming violations introduced by this migration.

The simplification pass reran the full repository race suite with coverage, `go vet ./...`, the two Worker policy tests and Worker syntax validation. All passed. The resulting statement coverage is 58.0% repository-wide, 80.3% for `agent`, and 73.3% for `cmd/enclave-eino`. Shared fixture code is now in internal packages, whose calls from other packages are outside the default package-local coverage instrumentation. The code-size count includes physical Go, JavaScript and TypeScript lines (production, tests, examples and fixtures) and totals 14,998, down from 15,891.

### Eino migration review follow-up

The follow-up regression suite verifies explicit MCP resource-server selection, rejection of ambiguous links, propagation of HTTP 403 without fallback, synchronized ACP startup, the configured shell working directory, strict history decoding and tool-call linkage, and ACP terminal reason mapping for token limits, content filtering, cancellation and iteration exhaustion. The ordinary and race-enabled Go suites, Go vet, and both Worker policy tests passed. The worker process and startup tests passed ten consecutive race-enabled runs. The test-layout audit still reports pre-existing findings outside the extracted worker files.

The local tool security boundary is the provider sandbox. Filesystem and shell operations may access paths outside the configured working directory when the sandbox process has permission. The shell starts in the session directory. Production deployments that require a separate workspace security boundary must configure provider isolation. The Eino OpenAI-compatible adapter maps refusal termination when the model exposes it as a finish reason. It does not expose a separate refusal payload that accompanies `finish_reason: stop`.

The example persistence regression now exercises a cancelled turn with an unresolved tool call, reloads the saved session, dispatches a subsequent turn with valid canonical history, and verifies that the interrupted messages remain in the session file. Additional tests cover completed tool groups, truncated and failed turns, and recovery of legacy files with a trailing unresolved group. The full ordinary and race-enabled Go suites and Go vet passed.

A subsequent one-off live CLI verification used disposable Upstash and Sprites sandboxes with the fixture worker and authenticated HTTPS model/MCP gateway installed first. On each provider, the actual `internal/qualification/agent` binary completed two turns with one worker launch, cancelled a blocked MCP tool call with its unfinished group retained in `Interrupted`, reloaded the session file in a new invocation with rotated credentials and completed a third turn with a second worker launch. The canonical history contained 8 messages after cancellation and 12 after continuation. The demo `-delete` command succeeded and removed the local session file. Both providers passed. Production gateway credentials were unavailable.

### Live Eino qualification — 2026-12-24 UTC

`TestLiveEino` provisions a disposable sandbox using the existing provider client, uploads an architecture-matched worker and a test-only HTTPS gateway, and runs three actual Eino/ACP turns. The gateway verifies inference and MCP credentials, invokes a deterministic tool, and checks caller-supplied history after the first turn. The warm turn reuses the first process. A fresh SDK client starts the cold turn using the saved session reference and rotated inference/MCP credentials. Upstash also pauses before the cold turn. After Enclave resumes the sandbox, the test restarts the sandbox-local gateway on the same address. Sandbox deletion is registered before setup.

| Provider | First turn | Warm turn | Cold continuation | Result |
|---|---:|---:|---:|---|
| Upstash | 1.680 s | 0.305 s | 2.365 s | Pass, launches 1/1/2, including pause and wake |
| Sprites | 1.180 s | 0.266 s | 1.341 s | Pass, launches 1/1/2 |
| Cloudflare | — | — | — | Skipped, bridge URL unavailable |
| Munito | — | — | — | Skipped, API key unavailable |

Sprites initially timed out in test setup because its initial paused state wakes on command execution. The corrected lazy-wake setup passed. All created test sandboxes were cleaned up. The shared raw duplex checks also passed on both Upstash and Sprites. These are single-run fixture timings, so they establish warm process reuse and demonstrate its startup benefit for the tested environments. They do not measure real inference latency or provider-wide performance distributions. Production model/MCP gateway and application parity qualification remain pending.

Export the provider environment variables and run `ENCLAVE_LIVE=1 go test ./internal/agent -run '^TestLiveEino$' -v`. The test builds and transfers its own fixture binaries; no external model account or MCP service is required.

Run the individual raw provider checks with `ENCLAVE_LIVE=1 go test github.com/kelindar/enclave/driver/upstash/internal/upstash github.com/kelindar/enclave/driver/sprites/internal/sprites github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare github.com/kelindar/enclave/driver/munito/internal/munito -run '^TestLiveProcess$' -v`. Run remote fixture tests with `ENCLAVE_LIVE=1 go test ./internal/agent -run '^TestLiveEino$' -v`; only configured providers are provisioned. For actual inference and MCP, configure the `ENCLAVE_AGENT_*` settings in `.env.example` as exported variables and run `ENCLAVE_LIVE=1 go test ./internal/agent -run '^TestLiveGateway$' -v`. The latter requires an installed Eino ACP worker, a reachable model and MCP endpoint, expiring tokens, a read-only prompt and expected result. No real model/MCP credentials were available for the current qualification run. MCP image-resource parity remains unverified.

## Recovery guarantees

| Operation | Munito | Cloudflare Linux | Upstash Box | Fly.io Sprites |
|---|---|---|---|---|
| Read saved sandbox reference | `Status` | `Status` queries durable identity without starting a container | `Status` | `Status` checks name and immutable ID |
| Resume to continue work | `Resume` restores disk and RAM for a persistent sandbox | `Start` starts from the configured image; `Restore` selects an explicit writable filesystem snapshot | `Resume` or provider wake retains workspace | Provider auto-wake retains disk |
| Continue a previously running command | Poll provider-owned background commands until lost or retained output is exhausted; pause ends those commands | Bridge may expose retained jobs and surviving PTYs | Live shell disconnect ends the process; reattach is missing | `AttachTerminal` can rejoin a surviving exec session |
| Restore or branch from saved state | `Fork` branches a persistent sandbox and supports a files-only fork with `Memory` set to false; standalone snapshot object is missing | Restores a writable filesystem into a stopped logical sandbox without recovering memory or mounts | `CreateFromSnapshot` provisions a new box with an explicit network policy when required | `RestoreCheckpoint` rewinds the existing Sprite's filesystem |

## Release candidate checks

**2026-12-28 UTC · Preview only.** The working tree had no Git commit. The Go source and module fingerprint was `64251f56c6a2f012e19090438fd235519062f6c700f742b751c879d9c09e4219` (SHA-256 over sorted relative paths, each followed by NUL and the binary SHA-256 of its contents, for all Go files, go.mod and go.sum).

Go 1.26.4 on darwin/arm64 passed uncached ordinary and race-enabled tests, `go vet ./...` and `go mod tidy -diff`. Both README Go examples compiled together. The demo recovery tests simulate lost responses on all four providers. Live results below apply only to this candidate. The earlier Eino results above remain historical.

| Target | Tests | Result and blocker |
|---|---|---|
| Sprites | TestLive, TestLiveProcess, TestLiveEino/Sprites | Skipped. No dedicated account token exported. |
| Upstash | TestLiveCore, TestLiveProcess, TestLiveEino/Upstash | Skipped. No dedicated account key exported. |
| Cloudflare | TestLiveBridge, TestLiveProcess, TestLiveLifecycle, TestLiveEino/Cloudflare | Skipped. Bridge URL and token missing. |
| Munito | TestLive, TestLiveProcess, TestLiveEino/Munito | Skipped. API key missing. |
| Production model and MCP | TestLiveGateway | Skipped. Provider selection, installed worker and gateway test inputs missing. |

No sandboxes were created or needed cleanup. All four TestLiveEino children skipped, so the parent pass supplies no live evidence. Re-run with dedicated credentials exported and review individual results before marking [step 5](release-plan.md#5-qualify-the-release-candidate) complete.

```sh
ENCLAVE_LIVE=1 go test -count=1 -v github.com/kelindar/enclave/driver/sprites/internal/sprites github.com/kelindar/enclave/driver/upstash/internal/upstash github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare github.com/kelindar/enclave/driver/munito/internal/munito ./internal/agent -run '^TestLive(Core|Process|Bridge|Lifecycle|Eino|Gateway)?$'
```

## Verification gates

The test-only Worker bundles with Wrangler 4.171.0 using `--dry-run --containers-rollout none`. This verifies packaging with the current bindings and skips the Docker image build. There is no live Worker conformance result.

Freeze the shared interface after live lifecycle, execution, and binary-file checks pass for all four providers. To claim parity, expand grouped rows and record each in-scope operation's prerequisites, limits, preview status, and dated live result. Keep broader parity runs outside the committed suite and retain their results.

## Sources

- [Munito sandbox API](https://docs.munito.ai/api)
- [Cloudflare sandbox reference](https://developers.cloudflare.com/sandbox/reference/)
- [Upstash Box SDK source](https://github.com/upstash/box)
- [Fly Sprites API](https://docs.fly.io/sprites/api)
