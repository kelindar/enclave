# Remote agent execution (V1 specification)

> This record uses internal adapter and worker names. See the [public SDK migration guide](api.md) for application code.

## Goal

Extend Enclave so an application can run a conversational agent on a remote sandbox through one Go client. Preserve remote code execution through the existing `sandbox.Provider` interface. Noeti is the initial integration consumer, but the contract is application-independent.

The application selects the provider and agent client, owns conversation history and authorization, and controls sandbox lifetime. Enclave connects the client to the provider, starts or recovers the sandbox-resident Eino agent, streams a turn, and returns its outcome.

## SDK contract

The SDK uses Agent Client Protocol (ACP) v1. `agent.New` returns a concrete `*agent.Client`. Callers that need a test double can define an interface for the methods they use.

```go
type Provider interface {
    sandbox.Provider
    sandbox.ProcessOpener
}

func New(provider Provider, config Config) (*Client, error)
func (c *Client) Run(ctx context.Context, req Request, emit EventHandler) (Result, error)
func (c *Client) Cancel(ctx context.Context, ref SessionRef) error
func (c *Client) CancelAndWait(ctx context.Context, ref SessionRef) error
func (c *Client) DeleteSandbox(ctx context.Context, ref sandbox.SandboxRef) error
func (c *Client) Close() error

type SessionRef struct {
    Sandbox   sandbox.SandboxRef
    SessionID string
}

type EventHandler func(Event) error
```

- A concrete ACP client receives a configured `agent.Provider`, an absolute `Config.Cwd` and required `Config.Launch.Start` callback for the preinstalled Eino worker. Ordinary callers do not need a harness selector or a separate sandbox creation call.
- `Request` accepts ACP prompt content, caller-owned `[]*schema.Message` history, Eino instructions and local tool settings, optional existing session reference, optional existing sandbox for starting a new agent session, caller-supplied configuration for MCP servers and the model endpoint, and provider creation options where needed. Existing session, existing sandbox and nonzero creation options are mutually exclusive.
- Omitting both references creates a sandbox and agent session, then executes the prompt. An explicitly supplied existing sandbox is reused. A supplied session reference continues the native agent session in the referenced sandbox.
- `SessionRef` contains provider-issued identifiers. Applications persist it and retain the configuration of the client used to create it. Enclave requires no session database and introduces no additional generated session ID.
- `Result` includes the session reference whenever known, ordered ACP output, the structured message additions for the caller's next history, the native stop reason, and available usage information. The caller checks the error and `Result.Complete()`, then checks the combined transcript with `agent.ValidateHistory` before saving the messages exactly once. An interrupted tool-call group can be returned for inspection. Before another turn, the caller must reconcile or omit incomplete groups so all tool calls in canonical history have linked results. Preserve partial output on failure and retain the existing error-outcome semantics.
- `Cancel` requests cancellation of the active turn without deleting the sandbox. `DeleteSandbox` explicitly destroys the referenced sandbox. Deletion affects every session and file in the sandbox. On one client, deletion conflicts with an active turn or deletion on the same sandbox. New turns conflict while deletion is in progress.
- Missing optional configuration uses the provider or harness defaults. Pass supported configuration through directly, and return the actual error when a requested operation cannot be performed. Do not maintain an exhaustive provider capability matrix in the public API.

## Execution lifecycle and events

1. Validate the request target and run any launch preflight before resolving credentials. Resolve the existing sandbox or provision a new one. Restore a paused environment using the provider's normal lifecycle behavior. The caller may supply the adapter's existing create-recovery input.
2. Reuse an eligible connected ACP process or open a new one and negotiate supported capabilities. Start the Eino session when new; resume or load the existing ACP session when continuing on a new process. Pass the caller's complete canonical history in namespaced prompt metadata on every turn. Use `session/load` when `session/resume` is unavailable but loading is supported. Do not replay historical prompts or emit them as new turn output.
3. Emit a synchronous Enclave `session.ready` event containing the `SessionRef` before submitting the prompt. The application's event handler can persist the reference at this point. If the handler fails, return the error and the reference when known before submitting the prompt.
4. Submit the prompt and forward ordered ACP updates through the same event handler. The application consumes these updates directly on its existing execution path. No separate event service is needed.
5. Complete the turn using the ACP prompt response and its stop reason. Eino maps model `stop` to `end_turn`, `length` to `max_tokens`, refusal or content-filter termination to `refusal`, iteration exhaustion to `max_turn_requests`, and prompt cancellation to `cancelled`. Missing or unrecognized terminal reasons are errors. Successful completion leaves the sandbox available for subsequent turns. Releasing the local connection follows the underlying provider's documented process-survival semantics.

The stream carries text, reasoning updates when available, tool calls and results, permission activity, usage when available, and terminal outcomes. Represent agent updates using ACP types where possible. Session readiness and normalized execution completion are SDK lifecycle events. Preserve errors and unsupported capabilities rather than treating absent events as success. ACP permission requests require a caller decision when a handler is supplied; otherwise reject the request.

Each session accepts one active prompt. The application owns admission across its service instances. Cancellation of the Go context requests remote cancellation when the connection permits it. After five seconds without confirmation, close the process transport even if its ACP write is blocked. Event handlers execute synchronously and must return promptly; a handler can request cancellation with `Cancel`. Only use `CancelAndWait` from outside the turn. A successful request alone does not confirm cancellation. Distinguish a confirmed remote cancellation from an unknown outcome. Reconnection to still-running work is available where the provider and harness can support it.

If the sandbox has disappeared, return `sandbox.ErrNotFound`; the caller decides whether to create a replacement and reconstruct its conversation. If an active prompt was interrupted, reconcile the existing work where supported. Never automatically replay a prompt whose outcome is unknown. A disconnected event stream alone does not establish successful completion or cancellation.

### Turn correlation and recovery

Supply a distinct, non-secret `Request.TurnID` per attempt, up to 128 visible ASCII bytes without spaces. Enclave copies it to `Event.TurnID` and `Result.TurnID`, including failed attempts. Reusing it gives no deduplication guarantee. `Create.RequestID` retains its provider-specific creation meaning. `SessionRef.SessionID` identifies the ACP conversation. `ToolEvent.ID` identifies one tool call.

`agent.EinoLaunch` requires ACP v1 and Eino wire major 1. Custom Eino launchers should set `Launch.Eino`. Build versions are diagnostic. A compatible patch is accepted and missing requested features fail with `sandbox.ErrUnsupported` before prompt dispatch. Generic ACP launches can omit this negotiation when no Eino features are requested.

The worker sends `X-Enclave-Turn-ID` on inference and streamable HTTP MCP requests made for that turn, including initialization, discovery, reads and tool calls. Discovery runs on new and resumed workers. Background traffic has no turn guarantee. Stdio has no HTTP headers and SSE correlation remains unqualified. The header is reserved. Treat correlation as untrusted telemetry and authorize requests independently.

For local tools, `SessionUpdate` includes `Event.Tool` with `ID`, `Name`, `Origin` (shell, filesystem or skills), `Status`, `DurationMS` and a generic `Error` on failure. Match `in_progress` to `completed`, `failed` or `cancelled` by turn and call. A disconnect can leave an unmatched start. Keep normal ACP updates and results private because they can contain application data. MCP tools retain their standard ACP updates.

| Observation | Caller action |
|---|---|
| Preflight, admission or readiness failure | Check the operation on `*sandbox.Error`. A provisioning attempt can be unknown while no prompt ran. Keep any reference and reconcile creation separately. |
| Same native session already active on this client | Expect `sandbox.ErrConflict` and `NotDispatched`. Distinct sessions can run independently. Cancel by session. Coordinate across clients yourself. |
| Confirmed cancellation or turn limit | Keep the partial delta separate. Continue with the last complete, caller-approved transcript. |
| End turn or refusal | Check delivery errors, `Complete()` and `ValidateHistory` before committing once. |
| Possible dispatch without a trustworthy reply | Preserve the ID and `Unknown` outcome. Reconcile against caller-owned evidence before deciding whether to retry. |

No adapter offers an authoritative lookup for an individual Eino prompt. Sandbox status, process exit and resuming a session cannot establish completion. Enclave never replays the prompt. On recreation, omit the old session, provide the edited history and start a fresh session. Restore any referenced files separately. Inference formatting, structured output validation, repair and presentation remain with the caller. Normal streaming and final message delivery are unchanged.

### Warm ACP process reuse

Opt in with `Config.ProcessIdleTimeout`. The in-memory cache belongs to one `*agent.Client`, keyed by provider resource ID and native session ID. A completed turn may retain its process when its connection remains open, the provider reports the sandbox running, credentials satisfy the validity window, and the next request resolves to the same launch, model, MCP and external header configuration. A cache hit skips `Launch`, ACP `initialize` and `session/resume` or `session/load`. The event callback, permission handler, cancellation context and accumulated output are per turn. The cache does not change the persisted session reference or provide active-turn recovery across client instances.

The SDK still looks up the sandbox and resolves caller credentials before each run. An idle process is retired no later than its configured idle deadline or earliest supplied credential validity deadline. Changed launch or endpoint configuration, disconnection, pause or wake, cancellation and errors retire the process. Caller history is per-turn input and never invalidates a healthy worker by itself. Idle disconnection is observed through ACP connection completion. An idle process undergoing shutdown remains unavailable for reuse until its cleanup finishes. Where a subsequent request needs a fresh process, normal ACP session continuation applies. A connection can fail after the final health check; in that case, a possibly dispatched prompt is reported as an unknown outcome and is never replayed. There is no extra ACP ping or background execution service.

`Close()` releases cached processes concurrently, with at most eight shutdowns in progress, and prevents new runs on that client. Previously admitted turns may finish and release their processes. `DeleteSandbox` also discards cached processes for the sandbox. The default zero idle timeout retains the existing per-turn launch lifecycle. Callers opting in should keep launch-time setup stable between equal request configurations and account for provider runtime charges while idle.

## Authentication and configuration

Use one `External` entry in `Request.Outbound` for a shared HTTPS origin. Keep `Model.Auth` and the MCP server's `Auth` empty. Supply the bearer through `CredentialSource` only on provisioning or explicit replacement. Never put it in launch arguments, environment variables, MCP headers, snapshots or history. A matching host can receive requests from any sandbox process. Restrict gateway routes and token permissions and disable header reflection.

On Upstash, omit all external credentials on continuation. A warm worker keeps its original binding validity deadline even on omission. After eviction or a client restart the SDK cannot recover an omitted expiry. The caller tracks it and checks the remaining startup and execution budget on every turn. `MinimumTokenValidity` checks supplied credentials before dispatch. Expiry during a turn can cause a gateway rejection or an unknown outcome. There is no in-turn renewal or implicit retry. `errors.Is(err, agent.ErrRecreationRequired)` identifies an immutable binding that requires replacement or whose known validity window has closed. Keep the returned reference and let the caller decide when to recreate. Unsupported initial injection and transient provider errors remain separate.

Three kinds of authentication are independent: the SDK's provider management credentials, the harness's model endpoint credentials, and credentials used by the sandbox to call application APIs or MCP servers. Provider management credentials remain with the SDK client.

An application supplies endpoints, authentication settings, and a credential source. The source returns a token and its absolute expiration time. The application owns token issuance, audience, permissions, revocation and the decision to reuse a still-valid token.

```go
type CredentialSource interface {
    Token(ctx context.Context) (Token, error)
}

type Token struct {
    Value     string
    ExpiresAt time.Time
}
```

- Resolve provisioning credentials before creating the sandbox. Resolve internal model and MCP credentials after the sandbox is ready. A credential source may return an already-issued valid token. Request a replacement when the token expires or no longer meets the caller's configured validity requirement. Recheck the earliest supplied expiration before ACP session setup and immediately before dispatch, after the session-ready callback. If an already-applied binding cannot be renewed safely, return an authentication error and the known reference without dispatching the prompt. A new Chat Turn does not require a new token.
- Apply credentials to model and MCP configuration through the selected agent implementation. The application may supply different credentials per endpoint. The SDK supports caller-defined headers for application HTTPS endpoints where the delivery mechanism permits them.
- Prefer provider-controlled outbound header injection when requested and supported. With internal delivery, use the expiring credential through the harness's supported authentication configuration. Internal delivery exposes the token to code with sufficient sandbox access, so it requires caller consent. Never silently downgrade a requirement for external injection.
- External injection is available through Upstash Attach Headers and a suitably implemented Cloudflare outbound handler. Upstash's attached headers are immutable for a box; rotation of an attached token on the same box requires a different supported delivery mechanism. Return an error if the requested configuration cannot be updated. A nil `Request.Outbound` with no new external model/MCP credentials preserves existing bindings. An explicit empty `Outbound` slice clears all externally injected headers when no new external credentials are supplied. Any replacement is a complete map. Before replacing it, the client retires processes with incompatible header bindings in that sandbox and requires `Process.Wait()` to report an exit code without an error. Local connection closure, disconnection, unknown exit and shutdown timeout do not establish retirement. If retirement cannot be confirmed, the replacement and prompt are rejected before dispatch. The client retains unresolved retirement records across retries, including processes previously evicted from the idle cache. Subsequent prompts in that sandbox remain blocked once retirement is required until a late provider-confirmed exit is observed or the sandbox is successfully deleted. Ordinary idle eviction and client shutdown remain best-effort. Replacement is rejected while another turn in the same sandbox is active. The application owns coordination across separate clients and service instances. Confirming the ACP process exit does not guarantee that independently spawned child processes have exited. To preserve provider-configured bindings, omit the endpoint authentication setting and the outbound replacement. The caller remains responsible for the validity of preconfigured credentials. Explicit `Internal` or `External` delivery always requires a source, including on resumed sessions. Model and MCP authentication derive the endpoint from their containing configuration; an explicitly provided credential URL must match. Do not build an external proxy for providers without native support in V1.
- Credential sources and SDK-controlled credential values must not be serialized in session references, included in events, or exposed in printable errors. Emitted ACP data is copied before sanitization, and literal known tokens split across text chunks of the same type are redacted even when ordinary session updates interleave them. Bounded lookahead holds at most 32 updates in order while a possible token prefix remains unresolved. Permission requests and turn completion flush unmatched prefixes unchanged, as does the lookahead limit. Sanitization errors fail the turn. Agent-controlled output can encode, transform, or distribute secrets across independent fields and events; sanitization cannot enforce sandbox confidentiality. Use authenticated provider communications and HTTPS for remote application endpoints.
- No mid-execution credential refresh service in V1. The caller selects tokens that are valid for the expected run duration. An expired MCP token may lead to an HTTP 401 or a harness-level authentication failure; propagate it when the harness exposes it. Never replay a potentially dispatched tool call or agent prompt solely because authentication failed.

The Eino worker uses the caller's OpenAI-compatible model endpoint and Eino MCP adapter. Noeti's model gateway resolves the configured inference Connector and its upstream credentials. Its MCP gateway authorizes tool invocations and attachment access for the Chat and Execution. Enclave supplies connection configuration and transports. It does not implement application authorization or a model proxy.

## Attachments and files

Use ACP content blocks for agent prompts and results, including resource links. The application can expose attachment resources through caller-configured MCP servers. For Noeti, the prompt contains authorized attachment references and the agent obtains their contents through Noeti's MCP interface, with Noeti enforcing access to its Blobs. Noeti retains authoritative attachment metadata and history. Resource links use the ACP `_meta` key `enclave.dev/mcp-server` to identify a configured MCP server by name. A sole configured server is the default. Ambiguous or unknown names fail without sending the URI. A selected server's error is returned without trying another server.

The V1 local tool security boundary is the provider sandbox. Shell commands start in the ACP session working directory and skills are found under its `skills` directory. Filesystem and shell tools can access other paths permitted to the sandbox process. A strict subdirectory boundary requires additional provider isolation.

Keep the existing `ReadFile` and `WriteFile` methods available for general workspace setup, remote code execution, and retrieval of generated files. Noeti can introduce its own output-artifact handling independently. Verify that the Eino MCP adapter can consume MCP image resources before claiming parity with Noeti's current image attachment experience.

## Provider implementation and release gates

ACP requires a non-PTY bidirectional process connection with distinct standard output and standard error. The existing output streaming and merged PTY interfaces cannot carry ACP reliably. Introduce a narrow optional process transport interface in the sandbox package and implement it within the providers. The ACP client consumes that capability.

| Provider | Documented path | Implementation gap |
| --- | --- | --- |
| Upstash | Native non-PTY live WebSocket session with stdin and distinct stdout/stderr | Expose the existing bidirectional transport through the shared process interface. |
| Sprites | Native non-TTY WebSocket execution session | Expose its stdin, stdout and stderr channels through the shared process interface. |
| Cloudflare | Native Container API supports piped stdin/stdout/stderr | Extend Enclave's Worker bridge and client to transport those streams. |
| Munito | SSH remote command execution without allocating a PTY | Add the SSH-backed process transport, using provider-issued access credentials and verified server identity. |

Start with Upstash and Sprites, then Cloudflare and Munito. Validate the Eino ACP path independently of each provider's managed agent API. Use the preinstalled, versioned worker and caller-provided launch command. Document supported provider combinations and actual limitations; source documentation alone does not establish live interoperability.

## Deferred capabilities

- Provider-managed agent run APIs as alternative execution backends.
- Automated live credential renewal, custom external credential proxies and background agent-initiated callbacks beyond the configured authenticated outbound access.
- Advanced coding-harness behavior and provider-specific worker installation.
- Durable worker transcript storage. The caller passes canonical history on every turn.
- New Noeti attachment output formats or introduction of a general artifact store.

## Acceptance criteria

- Existing `sandbox.Provider` consumers and conformance tests continue to work without an agent client.
- New calls provision and execute an agent with a single `Run`. Repeated calls using the saved reference continue the same conversation with persistent workspace state, including after a client restart and supported provider pause.
- The session-ready callback receives recoverable identifiers before prompt dispatch; callback failure prevents dispatch. The caller can recover or clean up the created resource.
- Text updates arrive in order, native completion is distinguished from a broken stream, and remote cancellation reports its observed outcome accurately. An unknown prompt outcome is never automatically replayed.
- A caller-selected model endpoint and MCP server are used by Eino. Requests carry the caller-issued credential, including replacement credentials on a supported session recovery, and forbidden credentials or unsupported injection modes fail without a security downgrade.
- Caller history arrives on every turn, including warm reuse and cold recovery. The current input appears once, structured tool-call/result linkage survives serialization, and historical tool calls are never replayed.
- Valid tokens can be reused across turns; expired tokens are replaced before new prompt dispatch. Credential values do not appear in SDK references, event payloads, or printable errors.
- ACP content and MCP attachment resource references pass through without flattening or dropping supported fields. Existing file transfer continues to work for artifacts.
- Missing sandboxes produce a recoverable not-found error. Native failures propagate with enough outcome information to determine whether a mutation may have occurred.
- Use deterministic ACP fixtures to test the shared contract and opt-in live tests for every provider and harness combination claimed as supported. Live tests must cover the actual non-PTY transport, prompt completion, session continuation, credential reconfiguration, MCP invocation, cancellation, and file persistence. Record verified combinations and provider blockers in `docs/coverage.md`.

## References

- [ACP stable protocol](https://agentclientprotocol.com/protocol/v1/overview), [session setup](https://agentclientprotocol.com/protocol/v1/session-setup), [prompt turn](https://agentclientprotocol.com/protocol/v1/prompt-turn), [content](https://agentclientprotocol.com/protocol/v1/content), and [transports](https://agentclientprotocol.com/protocol/v1/transports).
- [Upstash live sessions](https://upstash.com/docs/box/overall/live-sessions), [agent API](https://upstash.com/docs/box/overall/agent), and [attached headers](https://upstash.com/docs/box/overall/attach-headers).
- [Sprites exec WebSocket protocol](https://docs.fly.io/sprites/api/2026-12-01/websockets/open-an-exec-session).
- [Cloudflare Container API](https://developers.cloudflare.com/containers/api/durable-object-container/) and [outbound traffic](https://developers.cloudflare.com/containers/configuration/outbound-traffic/).
- [Munito commands](https://docs.munito.ai/sandboxes/commands) and [SSH access](https://docs.munito.ai/sandboxes/ports-and-ssh).
