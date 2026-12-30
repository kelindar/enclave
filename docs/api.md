# Migrating to the smaller Enclave API

The root package is now `enclave`. The module path is unchanged. This release breaks source compatibility. Keep existing serialized workspace and conversation references.

## From v0.1.0

Replace `enclave.New` with `enclave.Create` and pass a recovery name as `enclave.WithName(name)`. After successful creation, use `defer box.Close()`. Closing an unnamed workspace requests deletion with an independent 30-second timeout. Named and reopened workspaces survive by default. Both constructors accept `enclave.WithDeleteOnClose(bool)`. Only `Create` accepts `WithName`.

`Open(ctx, provider, ref)` still requires a saved reference. Its new variadic signature affects code that assigns it to a fixed function type. Use `box.Delete(ctx)` for explicit deletion. Check the error if cleanup matters.

Replace `agent.New(box, agent.Config{})` with `agent.Create(box)`. Pass the same options to `agent.Open(box, ref, opts...)`. Omit the callback for simple prompts. Use `result.Text()` for plain text and `result.Output` for the full content.

| Previous setting | Option |
|---|---|
| Worker, directory | `WithWorker(argv...)`, `WithDir(path)` |
| Generic ACP worker | `WithACP(argv...)` |
| Model name | `WithModel(name)` |
| Instructions and tools | `WithInstructions(text)`, `WithLocalTools(names...)`, `WithMCP(servers...)` |
| Outbound headers | `WithOutbound(credentials...)` |

Group advanced settings in one `agent.WithSettings(agent.Settings{...})`. The last settings value replaces the previous one. Set `ModelURL` and `ModelAuth` together when supplying credentials. Set `MaxSteps`, `Temperature`, `Permission`, `IdleTimeout` and `MinimumTokenValidity` as needed. See the [worker example](agent-guide.md#model-and-tools).

For streaming files, replace `box.File(path).Read(ctx, dst)` with `box.Download(ctx, path, dst)` and `box.File(path).Write(ctx, src)` with `box.Upload(ctx, path, src)`. Pass event callbacks directly as `func(agent.Event) error`.

Driver constructors now accept variadic options. Replace `munito.Config{...}.Provider()` and `upstash.Config{...}.Provider()` with `munito.New(key, opts...)` and `upstash.New(key, opts...)`. Existing positional constructor calls still work.

## From earlier previews

Each provider is now a separate Go module. Change imports from `github.com/kelindar/enclave/<provider>` to `github.com/kelindar/enclave/driver/<provider>` for `cloudflare`, `munito`, `sprites` and `upstash`. Run `go mod tidy` after updating imports. The move keeps the package names and constructors. The old paths have been removed.

| Previous call or type | New application code |
|---|---|
| `sprites.New(sprites.Config{Token: token})` and `client.Create(ctx, opts)` | `box, err := enclave.Create(ctx, sprites.New(token))` |
| `sandbox.CreateOptions{RequestID: name}` | `enclave.Create(ctx, provider, enclave.WithName(name))` for durable provisioning |
| `sandbox.SandboxRef` | `enclave.Ref` returned by `box.Ref()` |
| Repeated provider calls with a saved reference | `enclave.Open(ctx, provider, ref)` once, then methods on the box |
| `client.Exec(ctx, ref, cmd)` | `box.Exec(ctx, cmd)` for direct arguments or `box.Run(ctx, script)` for trusted shell text |
| `client.ExecStream(ctx, ref, cmd, out, diag)` | Set `cmd.Stdout` and `cmd.Stderr`, then call `box.Exec(ctx, cmd)` |
| `ReadFile`, `WriteFile` | `box.Download(ctx, path, dst)`, `box.Upload(ctx, path, src)` for streams or `Read`, `Write` for bytes |
| `OpenProcess`, `OpenTerminal` | `box.Start(ctx, cmd)`, `box.Terminal(ctx, cmd)` |
| Process and terminal capability assertions | Save a nonempty `ID()`, then call `box.Attach` or `box.AttachTerminal`. Check for the `"unsupported"` category. |
| `agent.Client` with per-request targeting | `agent.Create(box, opts...)` or `agent.Open(box, saved, opts...)` |
| `agent.Request` | `session.Run(ctx, prompt)` or `session.Turn(ctx, turn, emit)` |
| `agent.SessionRef` | `agent.Ref` from `session.Ref()` or the ready event |
| `Cancel`, `CancelAndWait` | Cancel the context. Wait for the running call to return outside its callback. |
| `client.DeleteSandbox(ctx, ref)` | Finish active turns, close the session, then call `box.Delete(ctx)` |

## Provider-specific features

The public provider packages configure connections. Provider-native management operations such as snapshots, browser automation, Git helpers, network administration, detached commands and service management have no general public replacement. Use the provider's own API for those operations. The repository retains the adapters and qualification fixtures under `internal`. External applications cannot import them or supply a custom driver.

All drivers support `WithHTTPClient(client)` for HTTP API requests. It does not change WebSocket connections. Keep option inputs immutable while in use.

| Driver | Configuration |
|---|---|
| Cloudflare | `cloudflare.New(endpoint, token, opts...)` requires a bridge URL and bearer token. |
| Munito | `WithEndpoint(url)`, `WithTemplate(name)`, `WithOffline()` and `WithPersistent()`. Storage persistence is separate from deletion on close. |
| Sprites | `WithEndpoint(url)`. Call `sprites.AllowDomains(ctx, box, hosts)` on an existing Sprite to replace its network policy. |
| Upstash | `WithEndpoint(url)`, `WithRuntime(name)`, `WithSnapshot(id)`, `WithHeaders(headers)` and `WithAllowedDomains(hosts...)`. |

## Durable conversations

Configure the worker, model, MCP servers, credentials and permission callback with session options. Set `agent.Credential.Token` to a callback returning the token, its expiry and any error. Set `External` for provider-injected endpoint credentials. Additional outbound bindings always use provider injection. Scope credentials to their HTTPS endpoints. A nonzero idle timeout allows reuse between turns. Use one active session per sandbox when switching sandbox-wide credentials. Close the old session before opening a replacement. Coordinate access across service instances in the application.

For a chat service, use the durable transcript as the authority. Bind the saved session to its original workspace and send the full pre-turn history, including on warm turns. A non-nil empty slice explicitly starts with no history. The callback must persist the session reference before returning from the ready event. Keep requests and returned messages immutable while retained by the session. Commit a completed delta once, including its user input. Leave cancelled or uncertain turns out of the transcript until reconciled.

## Changes since the first revision of PR #1

The [runner example](../internal/qualification/chatrunner/runner.go) uses `session.Turn` for application-owned history. Supply a non-nil transcript on every subsequent Eino turn. The SDK keeps local history only for conversations that have never supplied an explicit transcript. Configure model credentials with `Settings.ModelAuth` and server credentials on each `MCPServer`. The default worker is `enclave-eino`. Use `WithWorker(argv...)` to override it.

`agent.Event` carries all updates. Compare `event.Type` with `agent.SessionReady` when persisting identity. The other event values are `session.update`, `permission.requested`, `permission.resolved`, `turn.completed` and `turn.failed`. Read tool progress from `event.Tool`. Permission decisions still use the synchronous permission callback.

Both `box.Start` and `box.Terminal` return a process with `Stdin`, `Stdout` and `Stderr` fields. A PTY merges output into stdout and supports `Resize`. Read through EOF before `Wait`. Closing PTY stdin disconnects it. The normalized status values are `pending`, `running`, `paused`, `stopped`, `failed` and `unknown`.

Use `errors.As` to inspect `*enclave.Error`. Its `Category()` returns `invalid`, `unsupported`, `not_found`, `conflict`, `auth`, `rate_limit`, `temporary`, `state`, `stale`, `recreate`, `exit`, `truncated` or `unknown`. A `recreate` failure means an immutable binding must be replaced. Inspect `Outcome` separately for `not_dispatched`, `rejected`, `confirmed` or `unknown`. Reconcile unknown outcomes before retrying.

## Inventory

The baseline is commit `9e0a0b1`, before PR #1. The count includes exported package names and public method sets on exported types, including promoted and interface methods. It counts a type alias and its accessible methods just like a defined type. Fields are shown separately. The six library packages exclude commands, examples, tests and Go-internal packages.

| Package | Before PR | Previous revision | Now | Fields before PR | Fields now |
|---|---:|---:|---:|---:|---:|
| root | 78 | 63 | 35 | 21 | 23 |
| agent | 48 | 29 | 27 | 59 | 33 |
| cloudflare | 58 | 1 | 3 | 41 | 0 |
| munito | 71 | 3 | 7 | 131 | 0 |
| sprites | 107 | 2 | 5 | 112 | 0 |
| upstash | 101 | 3 | 8 | 128 | 0 |
| **Total** | **463** | **101** | **85** | **492** | **56** |

The current API has 85 exported names and 56 fields.

<details>
<summary>root</summary>

**Before**

`Command`, `Command.Validate`, `CommandRef`, `CommandStarter`, `CommandStarter.StartCommand`, `Confirmed`, `CreateOptions`, `ErrAuth`, `ErrConflict`, `ErrInvalid`, `ErrNotFound`, `ErrRateLimit`, `ErrStale`, `ErrState`, `ErrTemporary`, `ErrUnknown`, `ErrUnsupported`, `Error`, `Error.Error`, `Error.Is`, `Error.Unwrap`, `Failed`, `HeaderProvisioner`, `HeaderProvisioner.CreateWithHeaders`, `HeaderUpdater`, `HeaderUpdater.UpdateHeaders`, `NotDispatched`, `Outcome`, `Paused`, `Pending`, `Process`, `Process.Close`, `Process.Stderr`, `Process.Stdin`, `Process.Stdout`, `Process.Wait`, `ProcessAttacher`, `ProcessAttacher.AttachProcess`, `ProcessOpener`, `ProcessOpener.OpenProcess`, `Provider`, `Provider.Create`, `Provider.Delete`, `Provider.Exec`, `Provider.ReadFile`, `Provider.Status`, `Provider.WriteFile`, `ReferencedProcess`, `ReferencedProcess.Close`, `ReferencedProcess.Ref`, `ReferencedProcess.Stderr`, `ReferencedProcess.Stdin`, `ReferencedProcess.Stdout`, `ReferencedProcess.Wait`, `Rejected`, `Result`, `Running`, `SandboxRef`, `SandboxRef.Validate`, `SandboxResumer`, `SandboxResumer.ResumeSandbox`, `State`, `Status`, `Stopped`, `Streamer`, `Streamer.ExecStream`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Resize`, `Terminal.Write`, `TerminalAttacher`, `TerminalAttacher.AttachTerminal`, `TerminalOpener`, `TerminalOpener.OpenTerminal`, `Unknown`, `UnknownState`

**After**

`Command`, `Create`, `Error`, `Error.Category`, `Error.Error`, `Error.Is`, `Error.Unwrap`, `Open`, `Option`, `Process`, `Process.Close`, `Process.ID`, `Process.Resize`, `Process.Wait`, `Provider`, `Ref`, `Result`, `Sandbox`, `Sandbox.Attach`, `Sandbox.AttachTerminal`, `Sandbox.Close`, `Sandbox.Delete`, `Sandbox.Download`, `Sandbox.Exec`, `Sandbox.Read`, `Sandbox.Ref`, `Sandbox.Run`, `Sandbox.Start`, `Sandbox.Status`, `Sandbox.Terminal`, `Sandbox.Upload`, `Sandbox.Write`, `Status`, `WithDeleteOnClose`, `WithName`

</details>

<details>
<summary>agent</summary>

**Before**

`Client`, `Client.Cancel`, `Client.CancelAndWait`, `Client.Close`, `Client.DeleteSandbox`, `Client.Run`, `Config`, `CredentialSource`, `CredentialSource.Token`, `Delivery`, `EinoLaunch`, `EinoSettings`, `EndpointCredential`, `ErrRecreationRequired`, `Event`, `EventError`, `EventHandler`, `EventType`, `External`, `Internal`, `Launch`, `MCPServer`, `ModelConfig`, `ModelConfig.ValidateEino`, `New`, `PermissionHandler`, `PermissionRequested`, `PermissionResolved`, `Provider`, `Provider.Create`, `Provider.Delete`, `Provider.Exec`, `Provider.OpenProcess`, `Provider.ReadFile`, `Provider.Status`, `Provider.WriteFile`, `Provision`, `Request`, `Result`, `Result.Complete`, `SessionReady`, `SessionRef`, `SessionUpdate`, `Token`, `ToolEvent`, `TurnCompleted`, `TurnFailed`, `ValidateHistory`

**After**

`Create`, `Credential`, `Event`, `MCPServer`, `Open`, `Option`, `Ref`, `Result`, `Result.Complete`, `Result.Text`, `Session`, `Session.Close`, `Session.Ref`, `Session.Run`, `Session.Turn`, `SessionReady`, `Settings`, `Turn`, `WithACP`, `WithDir`, `WithInstructions`, `WithLocalTools`, `WithMCP`, `WithModel`, `WithOutbound`, `WithSettings`, `WithWorker`

</details>

<details>
<summary>cloudflare</summary>

**Before**

`Backup`, `BackupOptions`, `Capabilities`, `Client`, `Client.AttachTerminal`, `Client.BackupDirectory`, `Client.CancelCommand`, `Client.Capabilities`, `Client.CommandStatus`, `Client.Create`, `Client.CreateWithHeaders`, `Client.Delete`, `Client.DeleteBackup`, `Client.Exec`, `Client.ExecStream`, `Client.InspectMount`, `Client.Lstat`, `Client.Mkdir`, `Client.Mount`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.OpenTerminalWithRef`, `Client.PreviewURL`, `Client.ReadCommandOutput`, `Client.ReadDirectory`, `Client.ReadFile`, `Client.Remove`, `Client.Rename`, `Client.Restore`, `Client.RestoreDirectory`, `Client.SetInactivityTimeout`, `Client.Snapshot`, `Client.Start`, `Client.StartCommand`, `Client.StartWithOptions`, `Client.Stat`, `Client.Status`, `Client.Stop`, `Client.Unmount`, `Client.UpdateHeaders`, `Client.WriteFile`, `CommandStatus`, `Config`, `DirectoryEntry`, `FileOptions`, `FileStat`, `MountOptions`, `MountState`, `New`, `Snapshot`, `StartOptions`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Ref`, `Terminal.Resize`, `Terminal.Write`

**After**

`New`, `Option`, `WithHTTPClient`

</details>

<details>
<summary>munito</summary>

**Before**

`BackgroundCommand`, `BackgroundCommand.UnmarshalJSON`, `BackgroundOptions`, `Client`, `Client.Create`, `Client.CreateNetwork`, `Client.CreateSSHAccess`, `Client.CreateTemplate`, `Client.CreateWithOptions`, `Client.Delete`, `Client.DeleteCommand`, `Client.DeleteFile`, `Client.DeleteNetwork`, `Client.DeleteTemplate`, `Client.DeployTemplate`, `Client.Exec`, `Client.ExecStream`, `Client.Fork`, `Client.GetCommand`, `Client.GetNetwork`, `Client.GetPort`, `Client.GetSSH`, `Client.GetSandbox`, `Client.GetTemplate`, `Client.JoinNetwork`, `Client.LeaveNetwork`, `Client.ListCommands`, `Client.ListFiles`, `Client.ListNetworks`, `Client.ListPorts`, `Client.ListSandboxes`, `Client.ListTemplates`, `Client.OpenProcess`, `Client.Pause`, `Client.ReadFile`, `Client.Resume`, `Client.ResumeSandbox`, `Client.SetPort`, `Client.SetSSHKeys`, `Client.SetTimeout`, `Client.SignPortURL`, `Client.SignalCommand`, `Client.StartCommand`, `Client.StartCommandWithOptions`, `Client.Status`, `Client.WriteFile`, `Config`, `CreateOptions`, `CreateTemplateOptions`, `DefaultEndpoint`, `FileEntry`, `ForkOptions`, `GPUOptions`, `GPUOptions.Validate`, `GPUTypeL4`, `Network`, `NetworkMember`, `New`, `Port`, `Provider`, `RegistryAuth`, `ResumeOptions`, `SSHInfo`, `SandboxInfo`, `SandboxListOptions`, `SandboxPage`, `StartupResult`, `Template`, `TemplateBuild`, `TemplateBuildError`, `TemplateOptions`

**After**

`New`, `Option`, `WithEndpoint`, `WithHTTPClient`, `WithOffline`, `WithPersistent`, `WithTemplate`

</details>

<details>
<summary>sprites</summary>

**Before**

`Checkpoint`, `CheckpointListOptions`, `Client`, `Client.AttachProcess`, `Client.AttachTerminal`, `Client.ChmodFile`, `Client.ChmodFileWithOptions`, `Client.ChownFile`, `Client.ChownFileWithOptions`, `Client.CopyFile`, `Client.CopyFileWithOptions`, `Client.Create`, `Client.CreateCheckpoint`, `Client.CreateService`, `Client.CreateServiceWithOptions`, `Client.Delete`, `Client.DeleteFile`, `Client.DeleteFileWithOptions`, `Client.DeletePrivilegesPolicy`, `Client.DeleteResourcesPolicy`, `Client.DeleteService`, `Client.Exec`, `Client.ExecHTTPStream`, `Client.ExecStream`, `Client.GetCheckpoint`, `Client.GetNetworkPolicy`, `Client.GetPrivilegesPolicy`, `Client.GetResourcesPolicy`, `Client.GetService`, `Client.GetServiceLogs`, `Client.GetURL`, `Client.KillSession`, `Client.ListCheckpoints`, `Client.ListFiles`, `Client.ListFilesWithOptions`, `Client.ListServices`, `Client.ListSessions`, `Client.ListSprites`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.OpenTerminalWithOptions`, `Client.ReadFile`, `Client.RenameFile`, `Client.RenameFileWithOptions`, `Client.ResolveName`, `Client.RestartService`, `Client.RestoreCheckpoint`, `Client.ServiceLogs`, `Client.SetNetworkPolicy`, `Client.SetPrivilegesPolicy`, `Client.SetResourcesPolicy`, `Client.SignalService`, `Client.StartService`, `Client.StatFile`, `Client.Status`, `Client.StopService`, `Client.Update`, `Client.UpdateNetworkPolicy`, `Client.WriteFile`, `Config`, `FileEntry`, `FileList`, `FileListOptions`, `FileMutationOptions`, `ListOptions`, `MemoryPolicy`, `NetworkPolicy`, `NetworkPolicyRule`, `New`, `NewName`, `Page`, `PrivilegesPolicy`, `ProgressEvent`, `PublicURLAuth`, `ResourcesPolicy`, `Service`, `ServiceActionOptions`, `ServiceLogEvent`, `ServiceLogStream`, `ServiceLogStream.Close`, `ServiceLogStream.Next`, `ServiceLogStream.ProcessAll`, `ServiceRequest`, `ServiceResult`, `ServiceSpec`, `ServiceState`, `ServiceStream`, `ServiceStream.Close`, `ServiceStream.Next`, `ServiceStream.ProcessAll`, `ServiceWithState`, `Session`, `SessionTerminal`, `SessionTerminal.Close`, `SessionTerminal.ExitCode`, `SessionTerminal.Read`, `SessionTerminal.Resize`, `SessionTerminal.SessionID`, `SessionTerminal.Write`, `SpriteInfo`, `SpriteURLAuth`, `TerminalOptions`, `URLAuth`, `URLSettings`, `UpdateOptions`, `WebSocketDialer`, `WebSocketDialer.DialContext`

**After**

`AllowDomains`, `New`, `Option`, `WithEndpoint`, `WithHTTPClient`

</details>

<details>
<summary>upstash</summary>

**Before**

`BoxInfo`, `BrowserContent`, `BrowserLink`, `BrowserScreenshotOptions`, `BrowserTab`, `BrowserTabOptions`, `Client`, `Client.BrowserCDPURL`, `Client.BrowserScreencastURL`, `Client.BrowserTabContent`, `Client.CloseBrowserTab`, `Client.Create`, `Client.CreateBrowserTab`, `Client.CreateFromSnapshot`, `Client.CreatePreview`, `Client.CreateSchedule`, `Client.CreateSnapshot`, `Client.CreateWithHeaders`, `Client.CreateWithOptions`, `Client.Delete`, `Client.DeletePreview`, `Client.DeleteSchedule`, `Client.DeleteSnapshot`, `Client.Exec`, `Client.ExecBuffered`, `Client.ExecCombinedStream`, `Client.ExecStream`, `Client.GetSchedule`, `Client.GitCheckout`, `Client.GitClone`, `Client.GitCommit`, `Client.GitCreateIssue`, `Client.GitCreatePR`, `Client.GitDiff`, `Client.GitExec`, `Client.GitPush`, `Client.GitStatus`, `Client.GitUpdateConfig`, `Client.ListBoxes`, `Client.ListBrowserTabs`, `Client.ListFiles`, `Client.ListPreviews`, `Client.ListSchedules`, `Client.ListSnapshots`, `Client.Mkdir`, `Client.NavigateBrowserTab`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.Pause`, `Client.PauseSchedule`, `Client.ReadBase64File`, `Client.ReadFile`, `Client.RemoveFile`, `Client.RenameFile`, `Client.ResolveName`, `Client.Resume`, `Client.ResumeSandbox`, `Client.ResumeSchedule`, `Client.ScreenshotBrowserTab`, `Client.ScreenshotBrowserTabBase64`, `Client.StatFile`, `Client.Status`, `Client.UpdateNetworkPolicy`, `Client.UpdateSchedule`, `Client.WriteBase64File`, `Client.WriteFile`, `Config`, `CreateOptions`, `DefaultBaseURL`, `DefaultMaxFileBytes`, `FileEntry`, `FileStat`, `GitCheckoutOptions`, `GitCloneOptions`, `GitCommitOptions`, `GitCommitResult`, `GitConfig`, `GitConfigUpdate`, `GitExecResult`, `GitIssueOptions`, `GitPROptions`, `Issue`, `NetworkPolicy`, `NetworkPolicy.MarshalJSON`, `New`, `Preview`, `PreviewInfo`, `PreviewOptions`, `Provider`, `PullRequest`, `RestoreOptions`, `Schedule`, `ScheduleOptions`, `ScheduleUpdate`, `Snapshot`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Resize`, `Terminal.Write`

**After**

`New`, `Option`, `WithAllowedDomains`, `WithEndpoint`, `WithHTTPClient`, `WithHeaders`, `WithRuntime`, `WithSnapshot`

</details>
