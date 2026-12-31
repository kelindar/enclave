package demo

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestEnv(t *testing.T) {
	t.Setenv("EXAMPLE_CHECK", "ok")
	e := MustLoadEnv("EXAMPLE_CHECK")
	assert.Equal(t, "ok", ValueOrExit(e.Get("EXAMPLE_CHECK"), nil))
	assert.NotEqual(t, Name(), Name())
}
