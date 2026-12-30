# Enclave remote agents V1 execution plan

> This record uses internal adapter and worker names. See the [public SDK migration guide](api.md) for application code.

Implement and verify a provider-independent Go client that can start and continue an Eino agent inside a remote sandbox using ACP. The agreed [remote agent specification](remote-agents.md) defines the product contract. This brief specifies the implementation order, tasks, verification evidence, and release gates.

## Scope and invariants

- Keep the existing `sandbox.Provider` API and remote code execution behavior compatible.
- Add a concrete `*agent.Client` with `Run`, `Cancel`, and `DeleteSandbox`. An ordinary caller invokes `Run` with no sandbox or session reference for the first turn and a saved session reference for later turns. The concrete client owns the selected provider and configured Eino ACP worker.
- Use stable ACP v1, the existing Go ACP library and one standalone Eino worker. The caller supplies history, instructions and local tool settings on every turn. Keep provider-specific installation and live credential renewal deferred as defined in the specification.
- Keep Enclave stateless across application instances. A session reference consists of the existing `sandbox.SandboxRef` and the native ACP session ID. The caller persists references and creation recovery inputs, controls admission and authorization, and decides when to delete the sandbox.
- Return provider and harness errors with the existing `sandbox.Error` classifications. Preserve known identities and partial output, distinguish confirmed execution outcomes from unknown outcomes, and never automatically repeat an ambiguous prompt or tool call.
- Use expirable caller-issued credentials for configurable model, MCP and application endpoints. Reuse valid credentials, replace them before prompt dispatch when required, and keep management credentials outside the sandbox. Preserve an explicit distinction between in-sandbox authentication and externally injected credentials.
- Keep attachment content and application authorization in the caller's MCP server. The application owns conversation history and attachment access. Enclave carries ACP content and supports workspace file operations.

### Expected use

The following sketch shows the integration boundary. The concrete ACP constructor will encapsulate its launch and provider configuration.

```go
var client *agent.Client = configuredClient

// First turn. Run creates the sandbox and agent session.
result, err := client.Run(ctx, request, onEvent)

// Later turn, possibly from a new instance of the application.
nextRequest.Session = &result.Session
result, err = client.Run(ctx, nextRequest, onEvent)
```

The application persists the reference synchronously on `session.ready`, before the first prompt is sent. It consumes ACP updates using the same callback and finalizes its Response only after a terminal result or an explicit failure. Intermediate model generations and individual tool completions do not finish the turn.

```mermaid
sequenceDiagram
    participant C as Caller
    participant E as Enclave agent client
    participant P as Sandbox provider adapter
    participant A as ACP agent
    participant G as Caller gateways
    C->>E: Run(input, session?, config)
    E->>P: Create or recover sandbox
    E->>P: Open non-PTY process transport
    E->>A: initialize and new/resume/load session
    E->>C: session.ready(ref)
    C-->>E: Persisted
    E->>A: session/prompt
    A->>G: Authenticated MCP and model calls
    A-->>E: session/update
    E-->>C: Ordered events
    A-->>E: Prompt result and stop reason
    E-->>C: Result and session reference
```

## Execution order

Each task is complete when its listed artifacts and checks exist. Keep a checkpoint log during implementation. Record the commit or working revision, commands and outcomes, known limitations, and remaining dependencies. A failed gate requires diagnosis and a targeted retry or a documented blocking condition before downstream functionality is claimed as complete.

| Checkpoint | Work | Depends on | Acceptance gate |
| --- | --- | --- | --- |
| 0 | Baseline, protocol and dependency review | Existing SDK | Existing suite passes or baseline failures are recorded. ACP package and protocol versions selected. |
| 1 | Non-PTY process contract and deterministic fixtures | 0 | True duplex IO proven locally, with separate stderr and reliable termination reporting. |
| 2 | Shared ACP client and session lifecycle | 1 | Fake agent completes an end-to-end two-turn run across independent client instances. |
| 3 | Endpoint configuration and expirable credentials | 2 | Fake endpoint and credential tests prove reuse, rotation, scope and safe failures. |
| 4 | Upstash process adapter | 1 | Unit and live process gates, followed by the agent suite from 2–3. |
| 5 | Sprites process adapter | 1 | Unit and live process gates, followed by the agent suite from 2–3. |
| 6 | Cloudflare bridge and process adapter | 1 | Bridge bundle and deployed process tests, explicit persistence and egress evidence. |
| 7 | Munito SSH process adapter | 1 | Verified SSH identity and live non-PTY execution, followed by the agent suite. |
| 8 | Eino worker configuration and real end-to-end verification | 2–7 as providers become available | Eino worker tested with model and MCP endpoints. |
| 9 | SDK release review and documentation | Prior checkpoints | Full regression pass, examples compile, provider coverage records actual evidence. |

The transport work can proceed independently after checkpoint 1. Prove the common contract using one provider before copying implementation assumptions into the others. Run Upstash and Sprites first, then Cloudflare and Munito, according to the agreed rollout.

### Implementation checkpoint log (2026-12-22 UTC)

| Checkpoint | Status | Evidence and remaining work |
| --- | --- | --- |
| 0 | Verified | Baseline 91 tests passed. Pinned `coder/acp-go-sdk` v0.20.0 and `x/crypto` v0.57.0; the ACP client runs over independent stream readers/writers. |
| 1 | Implemented and verified | Optional `ProcessOpener` and shared IO pump, local duplex tests, live raw transport on Upstash/Sprites. |
| 2 | Implemented and verified with fixtures | Single `Run`, native session ref, session-ready callback before prompt, resume/load, cancellation, partial results, admission and unknown outcome handling. Live remote fixture continuation passed on Upstash/Sprites. Active ACP turn recovery across a broken JSON-RPC connection remains unavailable. |
| 3 | Implemented, partial live qualification | Expirable sources, MCP settings, caller launch configuration, external header operations and default denial of unsupported delivery. Local authenticated endpoints and live remote token configuration fixtures cover reuse/replacement. Upstash native external injection passed through a live HTTPS echo endpoint using a disposable marker. Real Eino endpoint connectivity requires a prepared worker and credentials. |
| 4 | Live transport/fixture pass | Upstash environment arrays corrected after a live credential-delivery failure; repeated credential fixture passed. Pause/resume and deletion confirmed. |
| 5 | Live transport/fixture pass | Sprites raw process and live attachment passed; two-turn fixture and credential reconfiguration passed. A forced cold-sleep continuation remains unverified. |
| 6 | Implemented, live gate blocked | Bridge raw duplex and trusted outbound header endpoints, client WebSocket/request fixtures, Node host and redirect policy tests, Wrangler 4.171.0 dry-run pass. Missing deployed bridge credentials and durable container persistence verification. |
| 7 | Implemented, live gate blocked | Non-PTY minted SSH access, verified host-key callback, argument escaping and a real loopback SSH fixture passed. Missing Munito credentials for live verification. |
| 8 | Partial | Eino launch configuration, runnable example and opt-in `TestLiveGateway` implemented. No real inference/MCP gateway credentials or confirmed installed worker were available. Resource/image behavior and provider combinations remain to be qualified. |
| 9 | Partial release qualification | Local tests, race and vet checks passed during implementation; release support claims remain limited to the verified provider paths. See the dated [coverage matrix](coverage.md#remote-agent-coverage) for evidence. |

The executed live provider tests used disposable boxes/Sprites and registered cleanup on each known resource. `TestLiveGateway` requires explicit exported test credentials and expected output. Source and fixture evidence must not be interpreted as four-provider real-harness qualification.

### Review remediation (2026-12-23 UTC)

- [x] Split `Run` into request admission, sandbox preparation, ACP establishment and prompt execution. A single active turn cancellation context covers setup and prompt execution; the peer owns event failure state.
- [x] Resolve external provisioning credentials before creation and internal harness credentials after readiness. Track the earliest expiration and reject insufficient validity before session setup and prompt dispatch.
- [x] Enforce a cancellation deadline independent of ACP writes, closing the process transport if confirmation cannot be obtained.
- [x] Preserve omitted external settings and replace an explicitly supplied map, including an empty map. Reject replacement on immutable providers.
- [x] Project fresh ACP values for events, fix permission response leakage, redact literal tokens split across contiguous text chunks, preserve unmatched prefixes when switching update types, and fail on serialization errors.
- [x] Preserve launcher error classification, validate the derived credential endpoint and reject missing sources for all explicitly selected credential delivery, including existing sessions. Preserve preconfigured bindings by omitting authentication and outbound replacement.
- [x] Add focused regression tests and rerun the full race suite, vet and Worker policy tests. Existing live results remain historical; live provider and real-harness verification were not rerun.

### Warm process reuse extension

- [x] Support a positive `Config.ProcessIdleTimeout` to retain one healthy ACP process per session on the same client. Zero keeps the existing process lifecycle.
- [x] Resolve credentials and validate sandbox readiness before reuse. Skip launch and ACP session negotiation on unchanged configuration; retain the native session reference and emit readiness each turn.
- [x] Isolate turn callbacks, output, permission decisions and cancellation from the retained connection. Retire processes at idle timeout, credential expiry, failure, cancellation, disconnection, configuration change, sandbox deletion and client shutdown. Preserve unknown-outcome handling without prompt replay.
- [x] Cover reuse, fresh process fallback, rotation and expiry through deterministic ACP fixtures. Extend the opt-in live provider fixture with a warm turn and record the remaining live qualification in the coverage matrix.

### Warm process review remediation

- [x] Retire incompatible idle processes across the sandbox before header replacement; reject concurrent sibling turns during replacement and recheck credential validity after cleanup.
- [x] Observe ACP connection completion alongside the idle deadline. Centralize ownership transitions, retain closing entries until cleanup completes, and close independent processes with bounded concurrency outside the mutex.
- [x] Share Cloudflare WebSocket handshake setup and classify state, stale, authentication and other HTTP rejections consistently.
- [x] Validate static credential configuration once and negotiate capabilities once on fresh sessions. Preserve asynchronous expiration checks and revalidate capabilities for reused connections.
- [x] Consolidate cancellation and live fixture helpers. Cover redaction spanning interleaved ordinary updates with bounded lookahead and flush unmatched prefixes for synchronous permission requests.
- [x] Verify ordering, eviction, concurrency, handshake classification and warm startup avoidance using local fixtures. Live reuse and latency qualification remain pending.

### Confirmed retirement gate

- [x] Preserve both provider exit observation and local connection cleanup outcomes. Require a confirmed `Wait()` exit code before replacing sandbox-wide headers.
- [x] Keep compact outstanding process records per client until provider-confirmed exit or successful sandbox deletion. Unknown, disconnected and timed-out processes block replacement and prompt dispatch once retirement is required, including retries and previously evicted processes. Late confirmation can remove the gate.
- [x] Preserve best-effort idle eviction and client shutdown. Add fixture regressions for confirmed exit, unknown and absent exit codes, disconnection, prior eviction, timeout and subsequent retries. Verify zero header updates and zero additional prompts while unconfirmed.

The gate observes the ACP process only. Independently spawned child processes and cross-client coordination remain application/provider responsibilities.

## Checkpoint 0 — Baseline and contract review

### To-dos

- [ ] Read `sandbox.go`, the four provider clients, the [coverage matrix](coverage.md), and [Cloudflare bridge draft](cloudflare-bridge.md). Confirm the current repository state and preserve unrelated changes.
- [ ] Run the existing default Go suite and record test counts, failures and test skips. Confirm no live provisioning occurred.
- [ ] Review stable ACP v1 session setup, prompt lifecycle, transports, configuration, permissions, cancellation and resource content. Evaluate `github.com/coder/acp-go-sdk` first (candidate `v0.20.0`), which documents stream-based connections. The module targets Go 1.26 and currently has no ACP dependency. Pin the verified release with a compatible license and stable protocol.
- [ ] Verify that the chosen library's stream constructor (for the candidate, `NewClientSideConnection`) accepts independent `io.Reader` and `io.Writer` streams, handles a remote peer without launching a local child, supports cancellation and permission callbacks, and permits stderr to be drained separately. Use an existing example or a disposable local experiment before wiring providers.
- [ ] Pin the Eino worker dependencies and verify ACP metadata, MCP over HTTP, session continuation, OpenAI-compatible inference, and token usage. Record limitations of the worker and model endpoint.
- [ ] Freeze the public API sketch after a minimal transport and ACP interoperability proof. Reuse the existing `sandbox.Error` types and ACP content types. Avoid adding a separate protocol, registry of harness names, session database or event bus.

### Verification

```sh
rtk go test ./...
rtk go vet ./...
```

The dependency and protocol notes should record exact tested versions and source links. If the preferred ACP library cannot attach to duplex streams, evaluate one alternative Go implementation before choosing a small transport adapter. A new ACP protocol implementation is outside the planned work.

## Checkpoint 1 — Shared remote process transport

### To-dos

- [ ] Add a small optional process interface at the root sandbox package. Existing providers continue implementing `Provider` unchanged. The process capability opens a non-PTY command and separately exposes stdin, stdout, stderr, wait/exit status and close behavior.
- [ ] Give stdin an explicit end-of-input operation. A client must be able to write multiple messages without closing stdin after the first write. Draining stdout and stderr must not prevent writing or waiting for a response.
- [ ] Define wait and close precisely. A clean process exit is observed through the provider's documented exit signal. Socket EOF or local close without such evidence produces an unknown outcome. Remote cancellation is reported separately from releasing local IO.
- [ ] Preserve `Command` argument, directory and environment validation. Keep raw JSON-RPC bytes separate from terminal formatting, control records, stderr and provider framing. Do not impose the `Exec` 1 MiB result capture limit on the streamed protocol.
- [ ] Provide bounded buffering and backpressure. Coordinate concurrent readers/writers and process shutdown. Ensure a closed stream, timeout, short write or callback error releases blocked operations and goroutines.
- [ ] Where provider API supports attaching to a surviving process, expose it through a separate optional operation. Do not attempt to attach through a merged PTY. Keep provider-issued process IDs distinct from ACP session IDs.
- [ ] Build a reusable deterministic transport test helper under the existing conformance package or a nearby test-only package. Use the same contract checks for each provider. Build a local fixture process that echoes several stdin messages to stdout, writes independent noisy stderr, and exits with a selected code.

### Required checks

| Case | Expected evidence |
| --- | --- |
| Two requests on one open stdin | Both responses arrive before stdin closes. |
| Binary and UTF-8 data split across frames | Exact bytes reconstructed, with no inserted newline or terminal transformation. |
| Stderr before and during stdout | No stderr bytes appear on the protocol stream. |
| Data larger than 1 MiB | Stream is delivered through bounded buffers without truncation. |
| EOF on stdin | Process can finish normally and exit status is retained. |
| Abrupt transport loss | No synthetic success or exit status. |
| Context cancellation and close | Waiters unblock; remote outcome accurately classified. |
| Concurrent stderr drain and client input | Race detector passes; no deadlock. |

Gate: local fake process and transport contract pass. Existing `Exec`, `ExecStream`, and `Terminal` tests still pass.

## Checkpoint 2 — ACP client and lifecycle

### 2.1 Public package and run flow

- [ ] Add the application-independent `agent` package with `Client`, `Request`, `SessionRef`, `Event`, `EventHandler`, and `Result`. Use the existing root package for the sandbox reference and errors. Keep ACP wire types or their direct aliases for content, updates and stop reasons.
- [ ] Provide one ACP client constructor taking a provider and harness launch configuration. A configured client is the caller's dependency. Keep installation and launch details behind this constructor. Configure the executable, arguments, working directory and required settings without a shell where the provider supports argv.
- [ ] Define optional session and existing sandbox inputs. Validate mutual exclusion, nonempty native IDs, valid prompt content, and provider reference compatibility before mutation. A malformed request must return `ErrInvalid` with `NotDispatched` outcome.
- [ ] Implement implicit provisioning using the caller's provider creation options. Preserve any known sandbox reference when a later step fails. Reuse provider-specific recovery inputs, never synthesize a shared idempotency guarantee that an adapter cannot honor.
- [ ] Continue an existing session by checking the remote sandbox identity, waking or resuming through the provider adapter as supported, opening the process, initializing ACP and negotiating capabilities. Use the advertised `session/resume` operation first and `session/load` when supported as the alternative. If loading requires history replay, keep replay updates separate from the new prompt's output. Never silently create a new conversation if a requested native session is missing.
- [ ] Where the provider can reattach to a surviving process, recover known active work before dispatching a prompt. Otherwise a caller must resolve an ambiguous prior turn before invoking another. Reopening a completed conversation is separate from reattaching to work in progress.
- [ ] Emit `session.ready` synchronously with the provider sandbox reference and native agent session ID. Ensure callback ordering makes it possible for an application to persist the reference before any prompt side effect. A callback error prevents prompt submission and returns known references. Do not delete caller-owned or successfully created workspace state implicitly on a setup error.
- [ ] Send exactly one `session/prompt` per accepted `Run`. Marshal input using stable ACP content types. Use the terminal ACP response and stop reason to classify the run; emit normalized completion only after the underlying result is known. Keep partial content and available usage on error.
- [ ] Stream agent text, supported reasoning, tool activity, permission requests/results, native metadata and usage in order. Keep reasoning availability and usage optional. Use a serialized event callback. Bounded backpressure should abort or cancel safely on listener failure rather than drop events without notice.

### 2.2 Cancellation, permissions and recovery

- [ ] Track active calls within the client so two concurrent prompts for the same known session conflict. The application remains responsible for admission across distributed client instances; the SDK does not add a cross-process lock service.
- [ ] Connect context cancellation and `Cancel` to ACP cancellation. For independently invoked cancellation, find the matching active transport when available. If no active connection or provider-supported reattachment can establish cancellation, return the real unsupported, unavailable or unknown outcome instead of reporting success.
- [ ] Default permission requests to rejection. A caller-supplied handler may respond through the ACP permission request, with errors and timeouts causing denial or cancellation as appropriate. MCP tool authorization is enforced by the remote server separately.
- [ ] Implement `DeleteSandbox` through the owning provider's existing deletion API. The operation explicitly destroys the sandbox, including when the caller provided the existing sandbox. Do not link deletion to completion of ordinary turns.
- [ ] Return `ErrNotFound` if the sandbox or requested native agent session is gone. Preserve provider or harness limitations as an error if a stopped sandbox cannot restore the existing session. The caller decides whether to replace it.
- [ ] Ensure no automatic prompt retry occurs on disconnect, 401, provider rate limit, unknown start outcome or missing completion. Map observed pre-dispatch errors, explicit rejection, confirmed execution, and unknown failure to the existing outcome terms.

### 2.3 Deterministic ACP tests

Create a lightweight ACP fixture agent implementing initialize, session/new, session/resume or session/load, session/prompt, session/cancel and permission requests. It may be driven against the local fake process transport. Instrument exact method calls and ordering with test-controlled events, barriers and response errors.

| Scenario | Assertion |
| --- | --- |
| New session | One create, one native new session and exactly one prompt. `session.ready` precedes the prompt. |
| Existing sandbox | No additional sandbox creation; new ACP session is created in that sandbox. |
| Continuation in new client instance | JSON-round-tripped reference, same sandbox/native session, correct prior turn context and workspace bytes. |
| Resume unavailable, load advertised | Load succeeds; replayed history is excluded from new output. |
| Neither continuation method available | Return a relevant error and preserve the reference. |
| Paused sandbox | Provider resume/wake used; direct agent continuation works when state survives. |
| Deleted or stale sandbox/session | Error surfaces, no replacement created. |
| Provider response lost during create | No blind second create. Previously persisted recovery input is usable. |
| Session-ready callback fails | Reference returned if established, prompt count zero. |
| Ordered text, tool and reasoning updates | All supported fields and order preserved; optional usage remains optional. |
| Multiple model/tool operations | Turn completes only with native prompt result. |
| Cancelled or failed prompt | Stop reason and partial output retained; completion reflects observed state. |
| Network loss after prompt dispatch | `Unknown` outcome, exact prompt count stays one. |
| Callback failure after dispatch | Cancellation attempted, partial output returned, no replay. |
| Concurrent prompts against same session | Second call conflicts; independent sessions can progress. |
| Permission requested | Default denial; explicit approved and rejected decisions forwarded once. |
| Unsupported ACP protocol/capability | No prompt sent; meaningful error. |

Gate: a single fixture-backed `Run` provides the complete integration path. The two-turn test passes with a new client and deserialized reference, without relying on shared process memory in the SDK.

## Checkpoint 3 — Model, MCP and credential configuration

### To-dos

- [ ] Implement caller-supplied per-endpoint settings for model endpoint/model selection, MCP servers and optional HTTP application access. Support the ACP session MCP configuration for remote servers, and pass the actual harness-compatible model endpoint through the concrete launcher. Preserve preconfigured harness settings when a field is omitted.
- [ ] Add the existing agreed `CredentialSource`/`Token` contract. Resolve a token before provisioning when the delivery method requires provisioning-time configuration, and before dispatch when the token is needed by the harness. A source returning an existing unexpired token is valid; SDK invocations must not imply new token issuance.
- [ ] Reject a missing token, missing expiration, expired token or token that fails the caller's requested validity window before prompt dispatch. Use a controllable clock in tests. The credential source owns replacement and may be called again when validity changes. Require a replacement with sufficient validity, then fail if the source still cannot supply one. Never silently extend the expiration of a returned token.
- [ ] Keep the expiration and required minimum validity policy with the caller. The examples should select validity for their expected run duration. V1 does not assume a universal 15-minute lifetime or a token refresh endpoint inside Enclave.
- [ ] Reapply fresh MCP credentials on ACP session initialization/resume/load. Reapply model endpoint credentials through a supported harness configuration. If configuration only takes effect on process startup, establish a fresh connection to the harness when safe at a turn boundary and continue the original native session. If an update cannot be applied, return the error before dispatch.
- [ ] Support explicitly authorized internal delivery through supported environment or harness settings. Do not include provider management credentials or raw upstream model/connector keys when the caller supplies its own authenticated gateway. Ensure settings are confined to the intended sandbox and session.
- [ ] Implement externally injected headers through the provider adapters that support the technique. Restrict injection to the configured HTTPS host. Upstash attaches headers during box creation and cannot replace or read their values in place. Treat its attached headers as provisioning-only configuration. On continuation, the caller may rely on its still-valid previously configured binding by omitting that provisioning setting. Reject an explicit request to change the binding on an existing box. The caller must use a mutable delivery method or replace the sandbox when the immutable credential expires. Cloudflare injection depends on the deployed bridge and trusted outbound handler; prove the exact host and sandbox binding using fixture tests.
- [ ] When external delivery is required and unavailable, fail with `ErrUnsupported` or the actual provider error. Internal delivery must be explicitly allowed. No automatic downgrade or external proxy is introduced.
- [ ] Audit error and event projection. Session refs, formatted errors, diagnostic output controlled by Enclave, request debug logs and example output must exclude credential values. Redact known configured secret values in emitted diagnostics. Agent-controlled output is untrusted and can expose credentials available inside the sandbox, so external delivery remains a meaningful security requirement.
- [ ] On a credential authentication failure during a prompt, forward the failure if the harness exposes it and preserve the actual outcome; do not restart the prompt automatically. The SDK should not depend on the model interpreting an MCP authentication error.

### Credential and endpoint tests

Use a controlled HTTPS MCP endpoint and model endpoint fixture. The server asserts the expected audience/host, header and payload, records calls without logging credential bytes, and rejects expired or revoked tokens. Use dummy token values and a deterministic clock for local tests. A live harness test must use an endpoint reachable from the sandbox and authenticated with disposable test credentials.

| Scenario | Expected evidence |
| --- | --- |
| First run with token A | Correct header reaches only the intended destination. |
| Second run with still-valid A | Source can return A, no new token issuance, same session continues. |
| A expired before a later run | Source returns B; the next outbound request uses B; no call uses expired A. |
| Source fails or returns expired B | Prompt is never dispatched; error describes authentication failure without revealing token. |
| Recovered sandbox with changed MCP token | New configuration takes effect when ACP reconnects to the server. |
| Recovered sandbox with changed model token | Harness reconnect/start configuration uses B and continues original session. |
| External injection requested on unsupported path | Explicit error, no credential placed in the sandbox. |
| Immutable external header changed | Meaningful error, no silent retention or fallback to the old credential. |
| External injection and different host/redirect | Credential appears only at the intended HTTPS destination. |
| MCP returns 401 during a turn | Failure is reported when visible; prompt count remains one, no hidden refresh or replay. |
| Output and error paths contain a dummy secret | SDK-controlled diagnostic surfaces and serialized session metadata remain secret-free. |
| User supplies only existing provider setup | The working provider/harness default configuration is preserved. |

Gate: a local fake ACP agent can use configured MCP and model resources, continue a session with changed credentials, and fail before the prompt on invalid or unsupported configuration. Live tests in later checkpoints are required to establish that real harnesses honor the same settings.

## Checkpoints 4–7 — Provider adapters

Use the shared transport tests from checkpoint 1 and the shared agent tests from checkpoint 2. Every provider retains its existing constructor, HTTP authentication, lifecycle, file and command APIs. Provider-specific additions remain in that provider package and the ACP client consumes the common capability.

### Checkpoint 4 — Upstash

- [ ] Review `upstash/live_session.go`, `upstash/upstash.go`, `upstash/box_operations.go` and their fixtures. Reuse the non-TTY live-session handshake and frame routing. The existing output-only path sends `stdin_close` immediately; the new process path keeps it open for the ACP client.
- [ ] Implement stdin writes, explicit EOF, stdout/stderr demultiplexing, exit handling and bounded buffering. Preserve the existing PTY and output-only APIs. Upstash's live connection owns its process and cannot reattach after disconnection. Continuing a completed conversation requires a new ACP process and native session resume/load.
- [ ] Support paused-box wake/resume and explicit not-found handling. Keep the caller's fresh name for unknown creation recovery through `ResolveName`; native Upstash creation lacks the generic request idempotency capability.
- [ ] Add provisioning-time `attach_headers` support through the provider's documented API. Prove request serialization and the immutable-header update limitation. Support caller-authorized harness configuration for expirable credentials that must change between turns.
- [ ] Add provider fixtures for raw non-TTY frames, explicit stdin close, independent streams, abrupt connection loss, exit, paused-box continuation and auth propagation.
- [ ] Run disposable live raw-process and agent tests with `UPSTASH_BOX_API_KEY` and optional `UPSTASH_BOX_BASE_URL`. Test a fresh box, multiple turns, wake after pause, credential replacement through a mutable supported mechanism, and `DeleteSandbox`. Record any lifetime limits or default managed-runner configuration interference.

Gate: the ACP client works through Upstash native non-TTY command transport. A disconnected active process outcome is reported honestly, and a completed agent session can be loaded or resumed through a new connection where the harness persists its state.

### Checkpoint 5 — Sprites

- [ ] Review `sprites/terminal.go`, `sprites/client.go`, and the existing live/session tests. Reuse the non-TTY exec WebSocket request and framing, including stdin `0x00`, EOF `0x04`, stdout `0x01`, stderr `0x02`, and exit `0x03`, verifying the wire format against the provider version in use.
- [ ] Expose bidirectional streams with explicit stdin EOF. The current `execQuery` derives `stdin` from `tty`, so the non-PTY process request must explicitly enable stdin. Capture provider `session_info` where returned, and implement attachment using the saved native process ID when provided. Keep PTY behavior separate. Preserve stable `SandboxRef` validation by resource identity and name, and continue using never-reused names for recovery.
- [ ] Use native auto-wake/reattachment only where the current provider API exposes the required capability. Verify and explicitly select the documented `Sprites-Api-Version` for the raw process contract, including compatibility with the pinned existing SDK. Test the short disclosed reattachment window separately from completed conversation continuation. Compare retained disk state with process survival after cold sleep. Implement same-session continuation when the harness can reload from disk.
- [ ] Verify caller-authorized internal credential delivery at process launch and the next turn's replacement. Record the external injection gap unless a documented capability and live test establish it.
- [ ] Add parser and WebSocket fixtures for channel isolation, binary frames, EOF, exit, disconnect, attachment where supported and concurrent shutdown.
- [ ] Run live process and agent conformance using `SPRITES_TOKEN`. Test new and continued sessions, workspace persistence after wake, authenticated MCP/model requests, and deletion.

Gate: an existing `Run` request and event consumer work with Sprites without changing the application contract. Report any native process reattachment window and actual session persistence separately.

### Checkpoint 6 — Cloudflare

- [ ] Review `cloudflare/client.go`, `cloudflare/terminal_session.go`, `cloudflare/lifecycle_controls.go`, the [bridge contract](cloudflare-bridge.md), and `cloudflare/testdata/worker`. The current bridge supports output-only exec and merged PTY; extend the bridge's optional operations with a raw non-PTY process stream.
- [ ] Define the bridge duplex wire framing using the existing bridge conventions and the native Container API's piped stdin/stdout/stderr. Require authenticated upgrade, authorization of the specific sandbox and process, an explicit open handshake, channel separation, EOF and observed terminal status. Advertise the new optional operation through `/v1/capabilities`. Maintain compatibility with older bridge implementations.
- [ ] Implement the corresponding Go WebSocket client. Reuse shared validation and framing utilities. Retain the bridge's tombstone, stale identity, state and unsupported-operation semantics.
- [ ] Extend the disposable Worker so its raw transport can be verified. The Worker must forward stdin and output with bounded buffers and stop or report unknown on disruption. Test that opening or reconnecting does not accidentally launch another process.
- [ ] Add an optional outbound injection path to the bridge using a trusted Worker outbound handler bound to the specific sandbox. `cloudflare.Config.Authenticate` currently authenticates requests to the bridge itself; it does not authenticate sandbox outbound requests. Enforce HTTPS destination matching, check redirects and prevent caller-controlled host headers from routing credentials to another destination. Integrate with the existing configured network profile and secret binding strategy, with no credential exposed through container files or logs. Preserve older bridge compatibility and return unsupported if an operator has not enabled it.
- [ ] Resolve the persistence prerequisite explicitly: Cloudflare `Stop` or idle shutdown can discard writable container state without configured persistence. Validate continued session/workspace recovery with the bridge's actual configured storage or snapshot/restore policy. If it cannot preserve the native session after a stop, surface the limitation and record that the provider combination fails the pause/continuation gate. Do not claim all-provider durable parity based only on a successful active-container run.
- [ ] Add Go wire fixtures and Worker protocol tests, including unauthorized/foreign sandbox requests, capability absent, malformed frames, transport cut, tombstone replay, clean exit, paused/stopped state, stdout/stderr isolation, and outbound host/credential policy.
- [ ] Verify the bundle in `cloudflare/testdata/worker` with the existing Wrangler dry-run command. Then deploy the fixture to a disposable test account as described in its README. Use `ENCLAVE_CLOUDFLARE_URL` and `ENCLAVE_CLOUDFLARE_TOKEN` for live checks. Run raw protocol, agent lifecycle, credential injection and state persistence tests. Remove test resources after the run.

Gate: a deployed bridge passes the shared process and agent suite for the capabilities advertised. Document the exact bridge and container API versions. Compatibility is proven against the prior bridge contract, and continuation after stop is only marked supported when the durable session test passes.

### Checkpoint 7 — Munito

- [ ] Review `munito/client.go`, `munito/native_access.go`, and existing SSH metadata tests. The documented HTTP exec stream has no stdin channel; use the provider's documented SSH remote command path without allocating a TTY. Verify the exact SSH credential issuance and host trust flow first.
- [ ] Reuse `GetSSH`, `CreateSSHAccess` and the authenticated `SSHInfo.HostKey` metadata where supplied. The documented short-lived SSH access flow uses provider-issued access information and does not require generating a client key. Verify the exact authentication method and use it with `golang.org/x/crypto/ssh` for stdin/stdout/stderr streaming. Keep any client-side credentials local to the SDK. Verify the actual host key through the authenticated provider response or caller-supplied known-host configuration. Reject unknown or changed keys rather than introducing an insecure verification fallback.
- [ ] Preserve argv semantics when the SSH server accepts a command string. Use explicit safe argument escaping for every user-supplied argument and working directory; never directly interpolate raw values into a shell command. Verify multiline, spaces, quoting, wildcard characters and shell operators in fixtures and the live transport check.
- [ ] Surface distinct stdout/stderr, actual stdin EOF, wait and exit status through the shared process interface. Implement cancellation using observed SSH/provider semantics. Reuse provider pause/resume for restoring an existing sandbox and preserve provider-specific create idempotency semantics.
- [ ] Configure expirable caller-authorized credentials through supported remote harness settings. Named provider secrets are readable in the sandbox, and sandbox-level secret values are fixed at creation. The current SSH process path does not accept command-level provider secret bindings. Reconfigure the harness through a supported secure delivery path between completed turns and prove same-sandbox rotation in a live test. Do not place the management key into the remote process.
- [ ] Add a deterministic local SSH server fixture with a generated host key for transport and security tests. Test mismatched/unknown host keys, expired credentials, multiple writes, stderr isolation, shell argument preservation, remote exit, cancellation, and interrupted transport. Local tests must not initiate a real network provider session.
- [ ] Verify live operation using `MUNITO_API_KEY`, optional `MUNITO_ENDPOINT`, a suitable harness template, and documented SSH prerequisites. Test a new sandbox, same-session continuation, pause/resume, credential rotation, and cleanup. If host identity or non-PTY SSH behavior cannot be established safely, report the specific blocker and leave the provider unverified.

Gate: a real Munito SSH process runs ACP messages over independent channels. No TTY transformation, disabled host-key verification or unrelated provider privileges are required.

## Checkpoint 8 — Harness configuration and integration tests

### 8.1 Configure the Eino worker

- [ ] Provide the standalone Eino ACP worker and configure it with the caller’s OpenAI-compatible endpoint, model identifier, and expirable credential.
- [ ] Validate model configuration against a reachable fixture gateway that records the actual HTTP requests. Verify the harness sends the requested model, endpoint and token. Also run a disposable real model inference test against a configured upstream gateway when credentials are available.
- [ ] Configure the MCP endpoint using ACP session setup and resume/load. Use a real MCP server fixture exposing a read-only tool and a private resource. Confirm the actual harness discovers the tool, invokes it through the configured endpoint, and handles the returned result.
- [ ] Verify the same Eino worker on each qualified provider with deterministic model and MCP gateways. Reuse the existing Enclave client, provider transport, and event handling.
- [ ] Verify permission request handling, output types, stop reasons, optional usage and ACP resume capabilities of the Eino worker. Document unsupported fields instead of assuming feature parity from the ACP handshake alone.
- [ ] Demonstrate a preconfigured sandbox and an SDK-created sandbox with the same caller API. Use prepared images or caller-provided launch commands instead of requiring a full harness installer registry in V1.

### 8.2 Chat application integration test

Implement one executable example or integration fixture in Enclave that acts as a minimal application consumer. The fixture owns session persistence, credential issuance and MCP authorization. It should use public APIs only so it is a useful handoff for applications implementing a remote runner.

- [ ] Accept a text prompt. Supply model and MCP endpoint settings and bound, expiring test credentials. Assert the credentials used to manage the sandbox remain local.
- [ ] Persist the `session.ready` reference and structured updates. End the first client. Start a new client and continue using the serialized reference. Prove caller-supplied history restores context by asking a follow-up that depends on the previous turn.
- [ ] Give the agent an MCP resource link. The MCP fixture validates authorization and returns known attachment content. Verify the agent obtains and uses it without Enclave learning application Blob storage credentials. For image parity, verify a real harness and compatible model consume image content returned by MCP and derive the expected answer. If this path is unsupported, record it as an integration blocker instead of claiming image parity.
- [ ] Have the harness create a small artifact in its workspace. Retrieve it with the existing `ReadFile` API, compare its exact bytes, and confirm the same file survives a supported session continuation.
- [ ] Exercise a scoped callback endpoint if arbitrary outbound credentials are configured. Test allowed and denied requests, including expired credentials. MCP/model capability authorization stays with the fixture server.
- [ ] Trigger cancellation and interrupted execution. Confirm that only native terminal evidence completes the caller's recorded turn, and the application receives enough metadata to avoid repeating unknown work.
- [ ] Delete the sandbox through the client, then verify its absence or documented terminal state. Reopening the saved reference should report not found instead of creating another sandbox.

### 8.3 Live qualification matrix

Each cell represents a test to perform and record, rather than a claim of support today. Choose a fresh disposable sandbox for each combination. A provider is qualified for remote agents only after an actual ACP harness passes the mandatory scenarios supported by its advertised mode.

| Provider | Raw transport | Eino text/tool | Same session after client restart | Pause/wake continuation | Reconfigured model/MCP tokens | External injection | Cancel | MCP resource/image |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Upstash | Required | Required | Required | Required | Required via supported delivery | Create-only, qualify separately | Required, process may be connection-owned | Verify |
| Sprites | Required | Required | Required | Required | Required | Only if proven | Required | Verify |
| Cloudflare | Required | Required | Required | Required for durable claim | Required | Conditional on bridge implementation | Required | Verify |
| Munito | Required | Required | Required | Required | Required | Only if proven | Required | Verify |

Run the Eino worker on each reachable provider. Expand the provider compatibility table only for combinations actually verified. Record optional capabilities such as reattaching to active work separately from continuing a completed conversation. For any named blocker, record exact reproducible symptoms, what was tried, and what prerequisite is missing.

## Checkpoint 9 — Verification, documentation and release

### Automated test strategy

| Layer | Purpose | Execution |
| --- | --- | --- |
| Existing unit/conformance tests | Protect lifecycle, command, terminal, file and error compatibility | Default suite |
| Process transport tests | Contract-level duplex IO, framing, cancellation and lifecycle | Default suite with local fixtures |
| ACP session tests | Protocol and application callback behavior, failure phases and recovery | Default suite using deterministic fake agent |
| Credential endpoint tests | Expiry/reuse/replacement, host scoping, denial and secret-free diagnostics | Default suite using local fixture servers |
| Provider-specific wire tests | Requests, frame decoding, native errors, SSH/Worker auth and capability negotiation | Default suite |
| Race and regression tests | Concurrency, goroutine shutdown and shared state | Race detector and repeated focused cases |
| Provider live conformance | Actual process transport, lifecycle, API compatibility and state persistence | Explicit opt-in, disposable resources |
| Real harness integration | Actual ACP initialization, custom model and MCP connectivity, attachments and continuation | Explicit opt-in, documented model/harness setup |

### Verification commands

Run from the module root, unless the command explicitly targets the Worker directory. The existing `ENCLAVE_LIVE` guard remains the gate for provider provisioning. Default test commands run without live credentials or provider calls.

```sh
rtk go test -count=1 ./...
rtk go test -race ./...
rtk go vet ./...
rtk go test ./internal/agent/... -count=1
rtk go test github.com/kelindar/enclave/driver/upstash/internal/upstash github.com/kelindar/enclave/driver/sprites/internal/sprites github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare github.com/kelindar/enclave/driver/munito/internal/munito -count=1
```

Add new tests under the relevant packages and give the shared agent live test a clear `TestLiveEino` entry point with provider subtests. Reuse `internal/conformance.RequireLive` and cleanup helpers. Example live commands, once the test entry point exists:

```sh
ENCLAVE_LIVE=1 rtk go test ./examples/agent -run '^TestLiveEino/Upstash$' -v -count=1
ENCLAVE_LIVE=1 rtk go test ./examples/agent -run '^TestLiveEino/Sprites$' -v -count=1
ENCLAVE_LIVE=1 rtk go test ./examples/agent -run '^TestLiveEino/Cloudflare$' -v -count=1
ENCLAVE_LIVE=1 rtk go test ./examples/agent -run '^TestLiveEino/Munito$' -v -count=1
```

Verify the live command actually selects the named test and does not report zero tests or a skipped case as a pass. Use a separate explicit invocation for real harness/model tests that may accrue inference charges. Run the Cloudflare Worker `npx wrangler deploy --dry-run --containers-rollout none` inside its fixture directory before any live Worker verification.

### Live test setup and cleanup

- [ ] Document required existing provider environment variables in `.env.example`, plus the new opt-in harness launch/configuration and test gateway inputs needed by agent examples. Include placeholder values only. Use the current example environment loader when suitable.
- [ ] Use separate test account, namespace or project credentials where available. Use a fresh name or recovery input and register bounded cleanup as soon as a sandbox identity is known. Reconcile create failures using the provider's documented recovery behavior before retrying.
- [ ] Use explicit deadlines and controlled fixture inputs. Run tests in an order that limits unnecessary provisioning. Capture provider request IDs, state transitions, version details and redacted traces for failures. Never print secret values or raw auth headers in evidence.
- [ ] After each live suite, verify all disposable resources are removed. Record cleanup failure and the resource reference if remediation is required. Do not delete unrelated resources.
- [ ] Treat missing credentials, template setup, unavailable provider endpoints, unsupported capabilities, or a failing live test as unverified status in the coverage matrix. Distinguish `PASS`, `FAIL`, `SKIP`, and `UNVERIFIED` in the evidence.

### Documentation and final acceptance

- [ ] Add one clear Go example showing initial agent `Run`, synchronous reference persistence, continued conversation, caller credential source, MCP setup, cancellation and cleanup. Demonstrate the common interface with provider-specific setup only at client construction. Include how to use existing file APIs with the session's sandbox reference.
- [ ] Extend the README with the remote agent entry point, architecture boundary, prerequisites and environment variables, errors and supported providers. Clearly describe credential exposure and supported rotation behavior. Keep the existing sandbox examples working.
- [ ] Update `docs/coverage.md` with the new process and agent operations, exact driver and harness versions, per-provider verified/unsupported capabilities, dated test evidence and known blockers. Update the bridge contract and fixture setup instructions if the Cloudflare bridge wire API changes.
- [ ] Ensure existing example coverage checks and documentation for exported methods are satisfied. Build or run each new example against a fixture before relying on live setup.
- [ ] Review the implementation against [the V1 specification](remote-agents.md) and the acceptance gates in this document. Inspect changes for unnecessary SDK surface, application-specific assumptions, duplicated adapters, credential leakage, API-breaking changes and accidental automatic prompt retry.
- [ ] Run the full local and race suites after the final provider change. Complete required live qualification where the setup is available. Record any unsupported or unverified combination with a concrete reason and its impact on application integration.

## Release evidence and handoff

V1 is ready for application integration when at least one end-to-end ACP provider/harness combination proves the complete `Run` lifecycle, authenticated model and MCP calls with credential reuse/replacement, authoritative session continuation and cancellation. Full four-provider V1 coverage requires each provider to pass its mandatory live gates. A useful first integration can be delivered while a specific provider remains blocked, provided its unsupported combinations are documented and excluded from compatibility claims.

The final handoff must provide the public Go API, runnable example and configuration instructions, verified provider/harness matrix, existing and new test results, live resource cleanup results, and remaining provider limitations. In particular, call out whether Cloudflare can resume after stopped-container state loss, whether Munito's non-PTY SSH transport is supported with verified host identity, whether a requested external injection mechanism can rotate credentials, and whether the actual MCP image path preserves the application's current attachment experience.

The integrating application is responsible for its `agent.Runner`, Chat-owned sandbox/session reference persistence, durable execution admission, model and MCP gateways, issuance/revocation policy, Blob access, and mapping remote events to its existing Response and Execution lifecycle. Use the Enclave integration example as the contract test for that follow-on work.

## Deferred work

The agreed V1 deferrals remain in [remote-agents.md](remote-agents.md). Track provider-managed agent APIs, system prompt configuration, skill materialization, live credential renewal, richer proactive messaging, and dedicated output artifact handling separately. Bring them into scope only after their requirements are agreed, except for incidental support already supplied by the selected ACP interfaces.
