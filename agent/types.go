package agent

import runner "github.com/kelindar/enclave/internal/agent"

// Ref identifies a conversation in its owning sandbox.
type Ref = runner.SessionRef
type Result = runner.Result
type Settings = runner.EinoSettings
type Model = runner.ModelConfig
type MCPServer = runner.MCPServer
type Credential = runner.EndpointCredential
type Token = runner.Token
type Event = runner.Event
type EventType = runner.EventType
type ToolEvent = runner.ToolEvent

const (
	Internal            = runner.Internal
	External            = runner.External
	SessionReady        = runner.SessionReady
	SessionUpdate       = runner.SessionUpdate
	PermissionRequested = runner.PermissionRequested
	PermissionResolved  = runner.PermissionResolved
	TurnCompleted       = runner.TurnCompleted
	TurnFailed          = runner.TurnFailed
)

// ErrRecreationRequired indicates immutable external credentials must change.
var ErrRecreationRequired = runner.ErrRecreationRequired
