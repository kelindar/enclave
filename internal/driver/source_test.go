package sandbox

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sourceDriver struct{ Driver }

func (*sourceDriver) Create(_ context.Context, o CreateOptions) (SandboxRef, error) {
	return SandboxRef{ID: o.RequestID}, nil
}

func TestSource(t *testing.T) {
	p := new(sourceDriver)
	_, err := Bind(Source{})
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = Bind(Configure(p, ErrAuth))
	assert.ErrorIs(t, err, ErrAuth)
	src := Configure(p, nil)
	b, err := Bind(src)
	require.NoError(t, err)
	assert.Same(t, p, ProviderOf(b))
	ref, err := Create(t.Context(), src, "")
	require.NoError(t, err)
	assert.Regexp(t, "^enclave-[0-9a-f]{24}$", ref.ID)
	ref, err = Create(t.Context(), src, "chosen")
	require.NoError(t, err)
	assert.Equal(t, "chosen", ref.ID)
}
