# Disposable bridge conformance Worker

Use this fixture in a dedicated Workers Paid test account. It implements the
core protocol, start/stop, raw process WebSockets and optional outbound HTTPS
header injection. It includes Go 1.26 for the PR example, blocks ordinary
container internet access, and authorizes requests using a single test-only
token. The trusted outbound handler is scoped to a sandbox and exact HTTPS
hostname, and refuses redirects. A harness using intercepted HTTPS must trust
the container CA at `/etc/cloudflare/certs/cloudflare-containers-ca.crt`.

Deploy from this directory with Docker running. Use a random `BRIDGE_TOKEN`
of at least 32 characters.

```sh
npm install
npx wrangler deploy
npx wrangler secret put BRIDGE_TOKEN
```

The Worker requires the token. To check the bundle alone, run
`npx wrangler deploy --dry-run --containers-rollout none`.

Export `ENCLAVE_LIVE=1`, `ENCLAVE_CLOUDFLARE_URL`, and `ENCLAVE_CLOUDFLARE_TOKEN`.
Run `go test ./internal/cloudflare -run TestLive -v` from the module root. The fixture
uses the account's container quotas and a five-minute idle timeout. Delete
the test Worker and Container application after verification.
