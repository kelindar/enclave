# First SDK release plan

> This record uses internal adapter and worker names. See the [public SDK migration guide](api.md) for application code.

The checklist covers all 12 findings from the second review. H and M indicate high and medium priority. The numbers match the review. Steps 1–4 passed local verification on 2026-12-28. Step 5 remains open. See the [qualification record](coverage.md#release-candidate-checks). Keep provider-specific `RequestID` semantics and the six-method `sandbox.Provider` unchanged.

Start collecting provider prerequisites immediately. Implement steps 1–4 in order, then qualify the exact release candidate in step 5. Add each regression test in the same change as its fix. Update affected examples and documentation alongside each public change.

## 1. Reject invalid requests before provisioning

- [x] **H2 · Eino preflight.** Separate validation of a launch request from starting the worker. The existing `Launch` function type cannot identify an Eino launcher. Give the built-in Eino launcher a validation step that runs before credential resolution, creation or header updates. Keep custom launch functions usable through an adapter and update the demo upload launcher and live fixtures to opt into the Eino checks. Share validation with direct Eino launch calls. Accept an empty model for a preconfigured worker. Otherwise require a usable name and endpoint. Preserve name-only custom launchers used in [reuse tests](../internal/agent/reuse_test.go).
- [x] **M8 · Mutually exclusive targets.** In [request validation](../internal/agent/client.go), reject nonzero `Create` options with either `Session` or `Sandbox`. Continue accepting zero options. Clear creation options when [the demo](../examples/qualification/main.go) and [live gateway test](../examples/agent/main_test.go) switch to continuation.

**Pass when** table tests cover each target combination, incomplete model settings, preconfigured workers and custom launchers. Invalid requests return `ErrInvalid` with `NotDispatched` and zero provider, credential source or worker calls. A two-turn run provisions once.

## 2. Make cancellation, deletion and worker cleanup predictable

- [x] **H1 · Callback cancellation.** Make `Client.Cancel` request cancellation and return without waiting for the active turn. Move the current confirmation behavior to `Client.CancelAndWait` for callers outside callbacks. Share active-turn lookup and cancellation so the waiter observes the exact turn it cancelled. Check an already-cancelled caller context before acting. Update confirmation tests and document the behavior change. Demonstrate calling `Cancel` synchronously from an event handler, returning promptly and inspecting the eventual `Run` result. Never report a cancellation request as confirmation.
- [x] **H3 · Delete admission.** Under the existing client mutex, exclude new admissions and concurrent deletes for the same provider and sandbox ID while deletion is in progress. Return `ErrConflict` with `NotDispatched` when a turn is active or another deletion owns the sandbox. Release the mutex before provider I/O. Release the guard on every return. Preserve unresolved process records on failure. Document that separate clients require application coordination.
- [x] **M10 · Unconfirmed process exits.** Exercise repeated disconnects and unknown process starts in [reuse tests](../internal/agent/reuse_test.go). Measure retained records and blocked waiters. Keep live processes individually tracked. Once a wait definitively ends without exit confirmation, consolidate equivalent unresolved records per sandbox. Preserve enough information to block incompatible header replacement. Never expire uncertainty on a timer. Retain late confirmation handling and clear records after confirmed deletion.

**Pass when** deterministic tests cancel at readiness and during streaming without hanging, distinguish pre-dispatch cancellation from confirmed and unknown remote outcomes, and preserve the existing five-second remote timeout. Race tests cover both orderings of Run and DeleteSandbox, duplicate deletes, failed deletion, unrelated sandboxes and credential rotation. Repeated identical failures leave bounded retained state without permitting unsafe rotation.

## 3. Protect history and recovery in the demo

- [x] **M6 · Turn completion.** Add `agent.Result.Complete() bool` for `end_turn` and `refusal` only. Define it as a stop-reason check. Callers must also check the returned error, since delivery can fail after a terminal response.
- [x] **M7 · History validation.** Expose `agent.ValidateHistory` using the existing [wire validator](../internal/einowire/metadata.go). Use it on the combined history before committing messages in the demo. Keep interrupted deltas separate and preserve legacy session recovery.
- [x] **H4 · Success-only cleanup.** Carry completion status through the batch and chat loops independently of errors. Permit `-delete-after` only when at least one turn ran and every turn completed, validated and persisted successfully. Keep explicit `-delete` available. Use a separate bounded cleanup context and retain the file if deletion fails.
- [x] **M9 · Pending creation.** Persist the provider and recovery input using the existing atomic session writer immediately before first provisioning. Abort on save failure. Replace pending state with the known sandbox or session as soon as available, including on setup failure. On restart, reconcile Sprites and Upstash by name and Cloudflare by ID. For Munito, attach the key as metadata and reconcile with a filtered read-only lookup. Do not retry creation when the idempotency window is uncertain. If ownership or outcome is uncertain, retain the pending record and explain recovery. Never silently provision again or replay a prompt. Store no credentials.

**Pass when** demo tests cover refusal, cancellation, both limits, unresolved tool calls, a completion callback error, mixed batches, empty chat, failed save and failed delete. Simulate a lost creation response and restart for each provider. Verify no duplicate creation, no prompt replay, no loss of interrupted messages and continued support for old session files.

## 4. Finish the public surface

- [x] **M12 · Sprites aliases.** Remove only `Chmod` and `Chown` from [Sprites](../driver/sprites/internal/sprites/native_filesystem.go). Remove the duplicate calls from [method examples](../driver/sprites/internal/qualification/demo_main_test.go). Retain `ChmodFile`, `ChownFile` and their options variants. Include migration names in release notes.
- [x] **M11 · Public documentation.** Review GoDoc for client construction, request targets, synchronous callbacks, cancellation, ownership of inputs and history, partial results, process reuse, shutdown and sandbox-wide deletion. Align the [README](../README.md), [guide](agent-guide.md) and [contract](remote-agents.md). Show cleanup after startup failure and the safe history append condition.

**Pass when** exported method coverage passes, both README snippets compile with their stated imports, and GoDoc explains the lifecycle without requiring internal packages. Run these from the module root with live tests disabled.

```sh
ENCLAVE_LIVE=0 ./scripts/test.sh
ENCLAVE_LIVE=0 ./scripts/test.sh -race
for module in . examples driver/*; do
    (cd "$module" && go vet ./... && go mod tidy -diff) || exit 1
done
```

## 5. Qualify the release candidate

- [ ] **H5 · Live evidence.** Use dedicated accounts and a deployed Cloudflare bridge. Check credentials, images, worker architecture and test endpoints before enabling billable runs. Run the provider tests below and the agent checks in [coverage](coverage.md). Record the revision, date, provider, test names, pass/fail/skip, blockers and cleanup outcome. Verify actual subtests ran. A skipped test provides no qualification evidence.

| Provider | Core and process tests | Additional checks |
|---|---|---|
| Sprites | TestLive, TestLiveProcess | Fresh name recovery and lazy wake |
| Upstash | TestLiveCore, TestLiveProcess | Named recovery, pause and resume |
| Munito | TestLive, TestLiveProcess | Persistent template and idempotency |
| Cloudflare | TestLiveBridge, TestLiveProcess, TestLiveLifecycle | Bridge capabilities and deleted ID handling |

For each supported combination, verify lifecycle, execution including nonzero exit, binary file round trip and duplex I/O. Run TestLiveEino for warm and cold turns, then verify cancellation, credential changes, MCP invocation and file persistence. Record TestLiveGateway against a real configured endpoint separately from fixture evidence. Confirm disposal of billable resources.

**Release decision.** Follow the [existing verification gates](coverage.md#verification-gates). Hold the stable shared contract until core checks pass on all four providers. If publishing a preview earlier, mark unqualified combinations experimental in the README and coverage table and list exactly what was tested. Do not claim agent support based on core checks alone.
