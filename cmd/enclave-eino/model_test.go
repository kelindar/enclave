package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestModelConfig(t *testing.T) {
	const endpoint = "https://model.example/v1"
	const missing = "ENCLAVE_MODEL_URL and ENCLAVE_MODEL_NAME are required"
	for name, tc := range map[string]struct{ url, model, want string }{
		"missing url":      {" ", fixtureName, missing},
		"missing name":     {endpoint, "", missing},
		"invalid endpoint": {"file:///model", fixtureName, "invalid model endpoint"},
		"configured":       {endpoint, fixtureName, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ENCLAVE_MODEL_URL", tc.url)
			t.Setenv("ENCLAVE_MODEL_NAME", tc.model)
			t.Setenv("ENCLAVE_MODEL_HEADER", "")
			model, err := newModel(t.Context(), nil)
			if tc.want != "" {
				assert.EqualError(t, err, tc.want)
				assert.Nil(t, model)
				return
			}
			assert.NoError(t, err)
			assert.NotNil(t, model)
		})
	}
}
