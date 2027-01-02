// Package sandbox defines the provisional contract for remote Linux sandboxes.
package sandbox

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// Provider translates remote operations. Applications own session history and recovery.
type Provider interface {
	Create(context.Context, CreateOptions) (SandboxRef, error)
	Status(context.Context, SandboxRef) (Status, error)
	Delete(context.Context, SandboxRef) error
	Exec(context.Context, SandboxRef, Command) (Result, error)
	ReadFile(context.Context, SandboxRef, string, io.Writer) error
	WriteFile(context.Context, SandboxRef, string, io.Reader) error
}

type Streamer interface {
	ExecStream(ctx context.Context, ref SandboxRef, cmd Command, stdout, stderr io.Writer) (Result, error)
}

// Process provides non-PTY, bidirectional command IO. Drain both output
// streams concurrently. Closing stdin signals EOF; Close releases the local
// connection. Wait reports an exit only when the provider observed one.
type Process interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Stderr() io.Reader
	Wait() (Result, error)
	Close() error
}

type ProcessOpener interface {
	OpenProcess(context.Context, SandboxRef, Command) (Process, error)
}

// ReferencedProcess exposes a provider-issued process identity for optional
// raw reattachment. The ID may be empty until provider metadata arrives. The
// agent session ID is independent of this reference.
type ReferencedProcess interface {
	Process
	Ref() CommandRef
}

type ProcessAttacher interface {
	AttachProcess(context.Context, CommandRef) (Process, error)
}

// SandboxResumer is implemented by providers that explicitly wake a paused
// sandbox without replacing its identity.
type SandboxResumer interface {
	ResumeSandbox(context.Context, SandboxRef) error
}

// HeaderProvisioner configures host-level outbound headers at creation.
// Headers are not delivered to the sandbox process.
type HeaderProvisioner interface {
	CreateWithHeaders(context.Context, CreateOptions, map[string]map[string]string) (SandboxRef, error)
}

// HeaderUpdater replaces externally injected headers where supported.
type HeaderUpdater interface {
	UpdateHeaders(context.Context, SandboxRef, map[string]map[string]string) error
}

// CommandStarter starts provider-owned work that can outlive its request.
// A returned reference does not imply that work survives a sandbox pause.
type CommandStarter interface {
	StartCommand(ctx context.Context, ref SandboxRef, cmd Command) (CommandRef, error)
}

// Terminal reads merged PTY output and writes stdin. Close releases the local
// connection. Whether the remote process survives depends on the provider.
type Terminal interface {
	io.ReadWriteCloser
	Resize(cols, rows uint16) error
	ExitCode() (int, bool)
}

type TerminalOpener interface {
	OpenTerminal(ctx context.Context, ref SandboxRef, cmd Command) (Terminal, error)
}

// TerminalAttacher reconnects to a surviving PTY by its saved ID.
type TerminalAttacher interface {
	AttachTerminal(ctx context.Context, ref CommandRef) (Terminal, error)
}

// CreateOptions.RequestID is a caller-persisted recovery input. Its meaning is
// adapter-specific. Adapters reject nonempty values they cannot honor.
type CreateOptions struct {
	RequestID   string
	IdleTimeout time.Duration
	Template    Template
}

// SandboxRef identifies a provider resource. The caller selects a client for
// the account or namespace that owns the resource.
type SandboxRef struct {
	Provider string `json:"provider"`
	ID       string `json:"id"`
	Name     string `json:"name,omitempty"`
}

func ValidateRef(r SandboxRef, provider string) error {
	if r.Provider != provider || strings.TrimSpace(r.ID) == "" {
		return &Error{Op: "validate sandbox reference", Kind: ErrInvalid, Outcome: NotDispatched}
	}
	return nil
}

type CommandRef struct {
	Sandbox SandboxRef `json:"sandbox"`
	ID      string     `json:"id"`
}

// Command runs Argv without an implicit shell. Dir and Env augment remote
// defaults when supported. Callers must not mutate either input during a call.
type Command struct {
	Argv []string          `json:"argv"`
	Dir  string            `json:"dir,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

func ValidateCommand(c Command) error {
	if len(c.Argv) == 0 || c.Argv[0] == "" {
		return &Error{Op: "validate command", Kind: ErrInvalid, Outcome: NotDispatched}
	}
	for _, arg := range c.Argv {
		if strings.ContainsRune(arg, 0) {
			return &Error{Op: "validate argument", Kind: ErrInvalid, Outcome: NotDispatched}
		}
	}
	if strings.ContainsRune(c.Dir, 0) {
		return &Error{Op: "validate working directory", Kind: ErrInvalid, Outcome: NotDispatched}
	}
	for key, value := range c.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, 0) {
			return &Error{Op: "validate environment", Kind: ErrInvalid, Outcome: NotDispatched}
		}
	}
	return nil
}

type State string

const (
	UnknownState State = "unknown"
	Pending      State = "pending"
	Running      State = "running"
	Stopped      State = "stopped"
	Paused       State = "paused"
	Failed       State = "failed"
)

type Status struct {
	State  State  `json:"state"`
	Native string `json:"native"`
}

// Result keeps partial output when a command's exit status cannot be recovered.
// A nil ExitCode means the exit status is unknown.
type Result struct {
	ExitCode        *int   `json:"exit_code"`
	Stdout          []byte `json:"stdout,omitempty"`
	Stderr          []byte `json:"stderr,omitempty"`
	StdoutTruncated bool   `json:"stdout_truncated,omitempty"`
	StderrTruncated bool   `json:"stderr_truncated,omitempty"`
}

type Outcome string

const (
	NotDispatched Outcome = "not_dispatched"
	Rejected      Outcome = "rejected"
	Confirmed     Outcome = "confirmed"
	Unknown       Outcome = "unknown"
)

var (
	ErrInvalid     = errors.New("invalid sandbox request")
	ErrUnsupported = errors.New("unsupported sandbox operation")
	ErrNotFound    = errors.New("sandbox resource not found")
	ErrConflict    = errors.New("sandbox resource conflict")
	ErrAuth        = errors.New("sandbox authentication or authorization failed")
	ErrRateLimit   = errors.New("sandbox provider rate limit")
	ErrTemporary   = errors.New("temporary sandbox provider failure")
	ErrUnknown     = errors.New("sandbox operation outcome unknown")
	ErrState       = errors.New("sandbox state does not allow operation")
	ErrStale       = errors.New("stale sandbox reference")
)

// Error omits the wrapped cause from its printable form. A provider response
// or an underlying transport error may contain application data.
type Error struct {
	Op         string
	Kind       error
	Outcome    Outcome
	RequestID  string
	RetryAfter *time.Time // Earliest suggested retry time, nil if absent or invalid.
	Cause      error
}

func (e *Error) Error() string {
	if e.Kind == nil {
		return e.Op + ": sandbox operation failed"
	}
	return e.Op + ": " + e.Kind.Error()
}

func (e *Error) Is(target error) bool {
	return target == e.Kind || (target == ErrUnknown && e.Outcome == Unknown)
}

func (e *Error) Unwrap() error { return e.Cause }

// Category returns a stable machine-readable failure category.
func (e *Error) Category() string {
	switch e.Kind {
	case ErrExit:
		return "exit"
	case io.ErrShortBuffer:
		return "truncated"
	case ErrInvalid:
		return "invalid"
	case ErrUnsupported:
		return "unsupported"
	case ErrNotFound:
		return "not_found"
	case ErrConflict:
		return "conflict"
	case ErrAuth:
		return "auth"
	case ErrRateLimit:
		return "rate_limit"
	case ErrTemporary:
		return "temporary"
	case ErrState:
		return "state"
	case ErrStale:
		return "stale"
	case ErrRecreationRequired:
		return "recreate"
	default:
		return "unknown"
	}
}

var ErrExit = errors.New("nonzero command exit")
var ErrRecreationRequired = errors.New("sandbox recreation required")

// Invalid reports a local validation failure before dispatch.
func Invalid(op string) error { return &Error{Op: op, Kind: ErrInvalid, Outcome: NotDispatched} }

// Unsupported reports an unavailable capability before dispatch.
func Unsupported(op string) error {
	return &Error{Op: op, Kind: ErrUnsupported, Outcome: NotDispatched}
}
