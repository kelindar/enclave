package enclave

import (
	"io"
	"testing"

	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
)

func TestCommand(t *testing.T) {
	c := Command{Argv: []string{"echo", "a b"}, Dir: "/tmp", Env: map[string]string{"LANG": "C"}, Stdout: io.Discard}
	assert.Equal(t, driver.Command{Argv: c.Argv, Dir: c.Dir, Env: c.Env}, c.command())
}

func TestErrorCategories(t *testing.T) {
	for _, tc := range []struct {
		kind     error
		category string
	}{
		{driver.ErrExit, "exit"}, {io.ErrShortBuffer, "truncated"}, {driver.ErrInvalid, "invalid"},
		{driver.ErrUnsupported, "unsupported"}, {driver.ErrNotFound, "not_found"}, {driver.ErrConflict, "conflict"},
		{driver.ErrAuth, "auth"}, {driver.ErrRateLimit, "rate_limit"}, {driver.ErrTemporary, "temporary"},
		{driver.ErrState, "state"}, {driver.ErrStale, "stale"}, {driver.ErrRecreationRequired, "recreate"}, {nil, "unknown"},
	} {
		t.Run(tc.category, func(t *testing.T) {
			e := &Error{Op: "read", Kind: tc.kind, Cause: io.ErrClosedPipe}
			assert.Equal(t, tc.category, e.Category())
			assert.NotContains(t, e.Error(), io.ErrClosedPipe.Error())
			assert.ErrorIs(t, e, io.ErrClosedPipe)
			assert.NotErrorIs(t, e, driver.ErrUnknown)
			e.Outcome = driver.Unknown
			assert.ErrorIs(t, e, driver.ErrUnknown)
		})
	}
}
