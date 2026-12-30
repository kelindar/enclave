// Package cloudflare connects Enclave to the Cloudflare sandbox bridge.
package cloudflare

import (
	"net/http"

	"github.com/kelindar/enclave"
	native "github.com/kelindar/enclave/driver/cloudflare/internal/cloudflare"
	driver "github.com/kelindar/enclave/internal/driver"
)

// New authenticates bridge requests with a bearer token.
func New(endpoint, token string) enclave.Provider {
	p, err := native.New(native.Config{Endpoint: endpoint, Authenticate: func(r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	}})
	return driver.Configure(p, err, nil)
}
