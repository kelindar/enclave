# Migrating to the smaller Enclave API

The root package is now `enclave`. The module path is unchanged. This release breaks source compatibility. Keep existing serialized workspace and conversation references.

| Previous call or type | New application code |
|---|---|
| `sprites.New(sprites.Config{Token: token})` and `client.Create(ctx, opts)` | `box, err := enclave.New(ctx, sprites.New(token))` |
| `sandbox.CreateOptions{RequestID: name}` | `enclave.Create(ctx, provider, name)` for durable provisioning |
| `sandbox.SandboxRef` | `enclave.Ref` returned by `box.Ref()` |
| Repeated provider calls with a saved reference | `enclave.Open(ctx, provider, ref)` once, then methods on the box |
| `client.Exec(ctx, ref, cmd)` | `box.Exec(ctx, cmd)` for direct arguments or `box.Run(ctx, script)` for trusted shell text |
| `client.ExecStream(ctx, ref, cmd, out, diag)` | `box.Stream(ctx, cmd, out, diag)` |
| `ReadFile`, `WriteFile` | `Download`, `Upload` for streams or `Read`, `Write` for bytes |
| `OpenProcess`, `OpenTerminal` | `box.Start(ctx, cmd)`, `box.Terminal(ctx, cmd)` |
| Process and terminal capability assertions | Save a nonempty `ID()`, then call `box.Attach` or `box.AttachTerminal`. Check for `enclave.ErrUnsupported`. |
| `agent.Client` with per-request targeting | `agent.New(box, config)` or `agent.Open(box, saved, config)` |
| `agent.Request` | `session.Run(ctx, prompt, emit)` or `session.RunTurn(ctx, turn, emit)` |
| `agent.SessionRef` | `agent.Ref` from `session.Ref()` or the ready event |
| `Cancel`, `CancelAndWait` | Cancel the context. Wait for the running call to return outside its callback. |
| `client.DeleteSandbox(ctx, ref)` | Finish active turns, close the session, then call `box.Delete(ctx)` |

## Provider-specific features

The public provider packages configure connections. Provider-native management operations such as snapshots, browser automation, Git helpers, network administration, detached commands and service management have no general public replacement. Use the provider's own API for those operations. The repository retains the adapters and qualification fixtures under `internal`. External applications cannot import them or supply a custom driver.

Upstash accepts a prepared snapshot and creation-time headers through `upstash.Config`. Munito accepts a template and offline mode through `munito.Config`. Sprites supports `sprites.AllowDomains`. The Cloudflare constructor expects a bridge endpoint and bearer token. Custom transports and launch callbacks are no longer public extension points.

## Durable conversations

Configure the installed worker, model, MCP servers, credential sources and permission callback once in `agent.Config`. Supply a type with `Token(context.Context) (agent.Token, error)` as the credential source. Scope credentials to their HTTPS endpoints. A nonzero idle timeout allows reuse between turns. Use one active session per sandbox when switching sandbox-wide credentials. Close the old session before opening a replacement. Coordinate access across service instances in the application.

For a chat service, use the durable transcript as the authority. Bind the saved session to its original workspace and send the full pre-turn history, including on warm turns. A non-nil empty slice explicitly starts with no history. The callback must persist the session reference before returning from the ready event. Keep requests and returned messages immutable while retained by the session. Commit a completed delta once, including its user input. Leave cancelled or uncertain turns out of the transcript until reconciled.

## Inventory

The baseline is commit `9e0a0b1`, before PR #1. The count includes exported package names and public method sets on exported types, including promoted and interface methods. It counts a type alias and its accessible methods just like a defined type. Fields are shown separately. The six library packages exclude commands, examples, tests and Go-internal packages.

| Package | Names before | Names after | Fields before | Fields after |
|---|---:|---:|---:|---:|
| root | 78 | 63 | 21 | 18 |
| agent | 48 | 29 | 59 | 51 |
| cloudflare | 58 | 1 | 41 | 0 |
| munito | 71 | 3 | 131 | 5 |
| sprites | 107 | 2 | 112 | 0 |
| upstash | 101 | 3 | 128 | 6 |
| **Total** | **463** | **101** | **492** | **80** |

The public name count fell by 78.2%. The root and agent packages together fell from 126 to 92. Most of the reduction comes from removing the public provider management APIs.

<details>
<summary>root</summary>

**Before**

`Command`, `Command.Validate`, `CommandRef`, `CommandStarter`, `CommandStarter.StartCommand`, `Confirmed`, `CreateOptions`, `ErrAuth`, `ErrConflict`, `ErrInvalid`, `ErrNotFound`, `ErrRateLimit`, `ErrStale`, `ErrState`, `ErrTemporary`, `ErrUnknown`, `ErrUnsupported`, `Error`, `Error.Error`, `Error.Is`, `Error.Unwrap`, `Failed`, `HeaderProvisioner`, `HeaderProvisioner.CreateWithHeaders`, `HeaderUpdater`, `HeaderUpdater.UpdateHeaders`, `NotDispatched`, `Outcome`, `Paused`, `Pending`, `Process`, `Process.Close`, `Process.Stderr`, `Process.Stdin`, `Process.Stdout`, `Process.Wait`, `ProcessAttacher`, `ProcessAttacher.AttachProcess`, `ProcessOpener`, `ProcessOpener.OpenProcess`, `Provider`, `Provider.Create`, `Provider.Delete`, `Provider.Exec`, `Provider.ReadFile`, `Provider.Status`, `Provider.WriteFile`, `ReferencedProcess`, `ReferencedProcess.Close`, `ReferencedProcess.Ref`, `ReferencedProcess.Stderr`, `ReferencedProcess.Stdin`, `ReferencedProcess.Stdout`, `ReferencedProcess.Wait`, `Rejected`, `Result`, `Running`, `SandboxRef`, `SandboxRef.Validate`, `SandboxResumer`, `SandboxResumer.ResumeSandbox`, `State`, `Status`, `Stopped`, `Streamer`, `Streamer.ExecStream`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Resize`, `Terminal.Write`, `TerminalAttacher`, `TerminalAttacher.AttachTerminal`, `TerminalOpener`, `TerminalOpener.OpenTerminal`, `Unknown`, `UnknownState`

**After**

`Command`, `Confirmed`, `Create`, `ErrAuth`, `ErrConflict`, `ErrInvalid`, `ErrNotFound`, `ErrRateLimit`, `ErrStale`, `ErrState`, `ErrTemporary`, `ErrUnknown`, `ErrUnsupported`, `Error`, `Error.Error`, `Error.Is`, `Error.Unwrap`, `Failed`, `New`, `NotDispatched`, `Open`, `Outcome`, `Paused`, `Pending`, `Process`, `Process.Close`, `Process.ID`, `Process.Stderr`, `Process.Stdin`, `Process.Stdout`, `Process.Wait`, `Provider`, `Ref`, `Rejected`, `Result`, `Running`, `Sandbox`, `Sandbox.Attach`, `Sandbox.AttachTerminal`, `Sandbox.Delete`, `Sandbox.Download`, `Sandbox.Exec`, `Sandbox.Read`, `Sandbox.Ref`, `Sandbox.Run`, `Sandbox.Start`, `Sandbox.Status`, `Sandbox.Stream`, `Sandbox.Terminal`, `Sandbox.Upload`, `Sandbox.Write`, `State`, `Status`, `Stopped`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.ID`, `Terminal.Read`, `Terminal.Resize`, `Terminal.Write`, `Unknown`, `UnknownState`

</details>

<details>
<summary>agent</summary>

**Before**

`Client`, `Client.Cancel`, `Client.CancelAndWait`, `Client.Close`, `Client.DeleteSandbox`, `Client.Run`, `Config`, `CredentialSource`, `CredentialSource.Token`, `Delivery`, `EinoLaunch`, `EinoSettings`, `EndpointCredential`, `ErrRecreationRequired`, `Event`, `EventError`, `EventHandler`, `EventType`, `External`, `Internal`, `Launch`, `MCPServer`, `ModelConfig`, `ModelConfig.ValidateEino`, `New`, `PermissionHandler`, `PermissionRequested`, `PermissionResolved`, `Provider`, `Provider.Create`, `Provider.Delete`, `Provider.Exec`, `Provider.OpenProcess`, `Provider.ReadFile`, `Provider.Status`, `Provider.WriteFile`, `Provision`, `Request`, `Result`, `Result.Complete`, `SessionReady`, `SessionRef`, `SessionUpdate`, `Token`, `ToolEvent`, `TurnCompleted`, `TurnFailed`, `ValidateHistory`

**After**

`Config`, `Credential`, `ErrRecreationRequired`, `Event`, `EventType`, `External`, `Internal`, `MCPServer`, `Model`, `New`, `Open`, `PermissionRequested`, `PermissionResolved`, `Ref`, `Result`, `Result.Complete`, `Session`, `Session.Close`, `Session.Ref`, `Session.Run`, `Session.RunTurn`, `SessionReady`, `SessionUpdate`, `Settings`, `Token`, `ToolEvent`, `Turn`, `TurnCompleted`, `TurnFailed`

</details>

<details>
<summary>cloudflare</summary>

**Before**

`Backup`, `BackupOptions`, `Capabilities`, `Client`, `Client.AttachTerminal`, `Client.BackupDirectory`, `Client.CancelCommand`, `Client.Capabilities`, `Client.CommandStatus`, `Client.Create`, `Client.CreateWithHeaders`, `Client.Delete`, `Client.DeleteBackup`, `Client.Exec`, `Client.ExecStream`, `Client.InspectMount`, `Client.Lstat`, `Client.Mkdir`, `Client.Mount`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.OpenTerminalWithRef`, `Client.PreviewURL`, `Client.ReadCommandOutput`, `Client.ReadDirectory`, `Client.ReadFile`, `Client.Remove`, `Client.Rename`, `Client.Restore`, `Client.RestoreDirectory`, `Client.SetInactivityTimeout`, `Client.Snapshot`, `Client.Start`, `Client.StartCommand`, `Client.StartWithOptions`, `Client.Stat`, `Client.Status`, `Client.Stop`, `Client.Unmount`, `Client.UpdateHeaders`, `Client.WriteFile`, `CommandStatus`, `Config`, `DirectoryEntry`, `FileOptions`, `FileStat`, `MountOptions`, `MountState`, `New`, `Snapshot`, `StartOptions`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Ref`, `Terminal.Resize`, `Terminal.Write`

**After**

`New`

</details>

<details>
<summary>munito</summary>

**Before**

`BackgroundCommand`, `BackgroundCommand.UnmarshalJSON`, `BackgroundOptions`, `Client`, `Client.Create`, `Client.CreateNetwork`, `Client.CreateSSHAccess`, `Client.CreateTemplate`, `Client.CreateWithOptions`, `Client.Delete`, `Client.DeleteCommand`, `Client.DeleteFile`, `Client.DeleteNetwork`, `Client.DeleteTemplate`, `Client.DeployTemplate`, `Client.Exec`, `Client.ExecStream`, `Client.Fork`, `Client.GetCommand`, `Client.GetNetwork`, `Client.GetPort`, `Client.GetSSH`, `Client.GetSandbox`, `Client.GetTemplate`, `Client.JoinNetwork`, `Client.LeaveNetwork`, `Client.ListCommands`, `Client.ListFiles`, `Client.ListNetworks`, `Client.ListPorts`, `Client.ListSandboxes`, `Client.ListTemplates`, `Client.OpenProcess`, `Client.Pause`, `Client.ReadFile`, `Client.Resume`, `Client.ResumeSandbox`, `Client.SetPort`, `Client.SetSSHKeys`, `Client.SetTimeout`, `Client.SignPortURL`, `Client.SignalCommand`, `Client.StartCommand`, `Client.StartCommandWithOptions`, `Client.Status`, `Client.WriteFile`, `Config`, `CreateOptions`, `CreateTemplateOptions`, `DefaultEndpoint`, `FileEntry`, `ForkOptions`, `GPUOptions`, `GPUOptions.Validate`, `GPUTypeL4`, `Network`, `NetworkMember`, `New`, `Port`, `Provider`, `RegistryAuth`, `ResumeOptions`, `SSHInfo`, `SandboxInfo`, `SandboxListOptions`, `SandboxPage`, `StartupResult`, `Template`, `TemplateBuild`, `TemplateBuildError`, `TemplateOptions`

**After**

`Config`, `Config.Provider`, `New`

</details>

<details>
<summary>sprites</summary>

**Before**

`Checkpoint`, `CheckpointListOptions`, `Client`, `Client.AttachProcess`, `Client.AttachTerminal`, `Client.ChmodFile`, `Client.ChmodFileWithOptions`, `Client.ChownFile`, `Client.ChownFileWithOptions`, `Client.CopyFile`, `Client.CopyFileWithOptions`, `Client.Create`, `Client.CreateCheckpoint`, `Client.CreateService`, `Client.CreateServiceWithOptions`, `Client.Delete`, `Client.DeleteFile`, `Client.DeleteFileWithOptions`, `Client.DeletePrivilegesPolicy`, `Client.DeleteResourcesPolicy`, `Client.DeleteService`, `Client.Exec`, `Client.ExecHTTPStream`, `Client.ExecStream`, `Client.GetCheckpoint`, `Client.GetNetworkPolicy`, `Client.GetPrivilegesPolicy`, `Client.GetResourcesPolicy`, `Client.GetService`, `Client.GetServiceLogs`, `Client.GetURL`, `Client.KillSession`, `Client.ListCheckpoints`, `Client.ListFiles`, `Client.ListFilesWithOptions`, `Client.ListServices`, `Client.ListSessions`, `Client.ListSprites`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.OpenTerminalWithOptions`, `Client.ReadFile`, `Client.RenameFile`, `Client.RenameFileWithOptions`, `Client.ResolveName`, `Client.RestartService`, `Client.RestoreCheckpoint`, `Client.ServiceLogs`, `Client.SetNetworkPolicy`, `Client.SetPrivilegesPolicy`, `Client.SetResourcesPolicy`, `Client.SignalService`, `Client.StartService`, `Client.StatFile`, `Client.Status`, `Client.StopService`, `Client.Update`, `Client.UpdateNetworkPolicy`, `Client.WriteFile`, `Config`, `FileEntry`, `FileList`, `FileListOptions`, `FileMutationOptions`, `ListOptions`, `MemoryPolicy`, `NetworkPolicy`, `NetworkPolicyRule`, `New`, `NewName`, `Page`, `PrivilegesPolicy`, `ProgressEvent`, `PublicURLAuth`, `ResourcesPolicy`, `Service`, `ServiceActionOptions`, `ServiceLogEvent`, `ServiceLogStream`, `ServiceLogStream.Close`, `ServiceLogStream.Next`, `ServiceLogStream.ProcessAll`, `ServiceRequest`, `ServiceResult`, `ServiceSpec`, `ServiceState`, `ServiceStream`, `ServiceStream.Close`, `ServiceStream.Next`, `ServiceStream.ProcessAll`, `ServiceWithState`, `Session`, `SessionTerminal`, `SessionTerminal.Close`, `SessionTerminal.ExitCode`, `SessionTerminal.Read`, `SessionTerminal.Resize`, `SessionTerminal.SessionID`, `SessionTerminal.Write`, `SpriteInfo`, `SpriteURLAuth`, `TerminalOptions`, `URLAuth`, `URLSettings`, `UpdateOptions`, `WebSocketDialer`, `WebSocketDialer.DialContext`

**After**

`AllowDomains`, `New`

</details>

<details>
<summary>upstash</summary>

**Before**

`BoxInfo`, `BrowserContent`, `BrowserLink`, `BrowserScreenshotOptions`, `BrowserTab`, `BrowserTabOptions`, `Client`, `Client.BrowserCDPURL`, `Client.BrowserScreencastURL`, `Client.BrowserTabContent`, `Client.CloseBrowserTab`, `Client.Create`, `Client.CreateBrowserTab`, `Client.CreateFromSnapshot`, `Client.CreatePreview`, `Client.CreateSchedule`, `Client.CreateSnapshot`, `Client.CreateWithHeaders`, `Client.CreateWithOptions`, `Client.Delete`, `Client.DeletePreview`, `Client.DeleteSchedule`, `Client.DeleteSnapshot`, `Client.Exec`, `Client.ExecBuffered`, `Client.ExecCombinedStream`, `Client.ExecStream`, `Client.GetSchedule`, `Client.GitCheckout`, `Client.GitClone`, `Client.GitCommit`, `Client.GitCreateIssue`, `Client.GitCreatePR`, `Client.GitDiff`, `Client.GitExec`, `Client.GitPush`, `Client.GitStatus`, `Client.GitUpdateConfig`, `Client.ListBoxes`, `Client.ListBrowserTabs`, `Client.ListFiles`, `Client.ListPreviews`, `Client.ListSchedules`, `Client.ListSnapshots`, `Client.Mkdir`, `Client.NavigateBrowserTab`, `Client.OpenProcess`, `Client.OpenTerminal`, `Client.Pause`, `Client.PauseSchedule`, `Client.ReadBase64File`, `Client.ReadFile`, `Client.RemoveFile`, `Client.RenameFile`, `Client.ResolveName`, `Client.Resume`, `Client.ResumeSandbox`, `Client.ResumeSchedule`, `Client.ScreenshotBrowserTab`, `Client.ScreenshotBrowserTabBase64`, `Client.StatFile`, `Client.Status`, `Client.UpdateNetworkPolicy`, `Client.UpdateSchedule`, `Client.WriteBase64File`, `Client.WriteFile`, `Config`, `CreateOptions`, `DefaultBaseURL`, `DefaultMaxFileBytes`, `FileEntry`, `FileStat`, `GitCheckoutOptions`, `GitCloneOptions`, `GitCommitOptions`, `GitCommitResult`, `GitConfig`, `GitConfigUpdate`, `GitExecResult`, `GitIssueOptions`, `GitPROptions`, `Issue`, `NetworkPolicy`, `NetworkPolicy.MarshalJSON`, `New`, `Preview`, `PreviewInfo`, `PreviewOptions`, `Provider`, `PullRequest`, `RestoreOptions`, `Schedule`, `ScheduleOptions`, `ScheduleUpdate`, `Snapshot`, `Terminal`, `Terminal.Close`, `Terminal.ExitCode`, `Terminal.Read`, `Terminal.Resize`, `Terminal.Write`

**After**

`Config`, `Config.Provider`, `New`

</details>
