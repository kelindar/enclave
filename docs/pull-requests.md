# Test the same Go pull request on each provider

Use the same PR URL with any of the four runnable examples. This public PR has a root Go module and runs with the Go standard library alone.

| Provider | Run | Setup |
|---|---|---|
| Fly.io Sprites | `go run ./examples/sprites-pr https://github.com/google/uuid/pull/183` | `SPRITES_TOKEN` |
| Upstash | `go run ./examples/upstash-pr https://github.com/google/uuid/pull/183` | `UPSTASH_BOX_API_KEY`. The example selects the [`golang` runtime](https://upstash.com/docs/box/overall/how-it-works). |
| Munito | `go run ./examples/munito-pr https://github.com/google/uuid/pull/183` | `MUNITO_API_KEY` and `MUNITO_GO_TEMPLATE`, the name or ID of a ready [custom template](https://docs.munito.ai/sandboxes/custom-templates) such as one built from `golang:1.26-bookworm`. |
| Cloudflare | `go run ./examples/cloudflare-pr https://github.com/google/uuid/pull/183` | `ENCLAVE_CLOUDFLARE_URL` and `ENCLAVE_CLOUDFLARE_TOKEN` for a deployed bridge with Go installed. The [fixture Worker](../driver/cloudflare/internal/cloudflare/testdata/worker/README.md) includes Go. |

Each entry point selects its adapter, runtime, and network settings. The [shared runner](../examples/internal/prreview/run.go) uses `box.File(path).Write` and `box.Exec` to upload the exact PR head to a disposable sandbox, stream `go test ./...`, report pass or fail and total statement coverage when available, and attempt cleanup. A failed test run exits nonzero.

Use a PR with a root `go.mod` to run tests. If the commit has no root `go.mod`, the runner verifies that the source unpacks in the sandbox and reports that it skipped Go tests. Sprites and Upstash allow the public Go module proxy, checksum database, and module download storage. The Munito and Cloudflare examples run Go dependency resolution offline, so use a standard-library-only PR, vendored dependencies, or an image with the required modules already cached.

Set `GITHUB_TOKEN` for a private PR. Add `-post` before the URL to publish a summary with the sandbox ID and provider. The token needs Pull requests write to post and Contents read to download the source from GitHub. If the bot can post reviews and you fetch source using separate credentials, pass `-source-git /path/to/repo` with the exact PR head available in that local Git repository. The runner rechecks the head SHA before publishing. Credentials stay on the runner.
