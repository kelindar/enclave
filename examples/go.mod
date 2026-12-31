module github.com/kelindar/enclave/examples

go 1.26.0

require (
	github.com/coder/acp-go-sdk v0.20.0
	github.com/kelindar/enclave v0.3.1
	github.com/kelindar/enclave/driver/cloudflare v0.0.0
	github.com/kelindar/enclave/driver/munito v0.0.0
	github.com/kelindar/enclave/driver/sprites v0.0.0
	github.com/kelindar/enclave/driver/upstash v0.0.0
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/Masterminds/semver/v3 v3.5.0 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/hashicorp/go-cleanhttp v0.5.2 // indirect
	github.com/modelcontextprotocol/go-sdk v1.9.1 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/prometheus/client_golang v1.20.5 // indirect
	github.com/prometheus/client_model v0.6.1 // indirect
	github.com/prometheus/common v0.55.0 // indirect
	github.com/prometheus/procfs v0.15.1 // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/superfly/client-signals/go v0.5.0 // indirect
	github.com/superfly/sprites-go v0.2.3 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
	golang.org/x/sync v0.20.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/term v0.47.0 // indirect
	golang.org/x/time v0.15.0 // indirect
	google.golang.org/protobuf v1.34.2 // indirect
)

replace github.com/kelindar/enclave => ..

replace github.com/kelindar/enclave/driver/cloudflare => ../driver/cloudflare

replace github.com/kelindar/enclave/driver/munito => ../driver/munito

replace github.com/kelindar/enclave/driver/sprites => ../driver/sprites

replace github.com/kelindar/enclave/driver/upstash => ../driver/upstash
