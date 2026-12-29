package enclave

import (
	"io"

	driver "github.com/kelindar/enclave/internal/driver"
)

// Ref is the serializable identity of a sandbox in its provider account.
type Ref = driver.SandboxRef

// Command runs an argument vector directly. With either writer set, Exec
// streams output and discards the unspecified stream. Leave both nil to capture.
type Command struct {
	Argv           []string
	Dir            string
	Env            map[string]string
	Stdout, Stderr io.Writer
}

func (c Command) command() driver.Command {
	return driver.Command{Argv: c.Argv, Dir: c.Dir, Env: c.Env}
}

// Result contains captured output and the exit code, if observed.
type Result = driver.Result

// Status reports the normalized state and native provider status.
type Status = driver.Status

// Error describes an operation failure. Check Category for the reason and
// Outcome for dispatch certainty. Never automatically replay an unknown outcome.
type Error = driver.Error
