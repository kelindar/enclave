package httpwire

import (
	"github.com/stretchr/testify/assert"
	"testing"
)

func TestCredentialHeader(t *testing.T) {
	for _, tc := range []struct{ header, token, name, value string }{
		{"", "key", "Authorization", "Bearer key"},
		{"authorization", "Bearer key", "Authorization", "Bearer key"},
		{"x-api-key", "key", "X-Api-Key", "key"},
		{"", "", "Authorization", ""},
	} {
		name, value := CredentialHeader(tc.header, tc.token)
		assert.Equal(t, tc.name, name)
		assert.Equal(t, tc.value, value)
	}
}
