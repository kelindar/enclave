package main

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestModelConfig(t *testing.T) {
	t.Setenv("ENCLAVE_MODEL_URL", "")
	t.Setenv("ENCLAVE_MODEL_NAME", "fixture")
	_, err := newModel(t.Context(), nil)
	require.Error(t, err)
	t.Setenv("ENCLAVE_MODEL_URL", "https://model.example/v1")
	t.Setenv("ENCLAVE_MODEL_NAME", "")
	_, err = newModel(t.Context(), nil)
	require.Error(t, err)
}
