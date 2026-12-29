// Package conformance hosts the opt-in live sandbox contract checks.
package conformance

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// RequireLive prevents provisioning unless the test suite was explicitly enabled.
func RequireLive(t *testing.T, keys ...string) {
	t.Helper()
	if os.Getenv("ENCLAVE_LIVE") != "1" {
		t.Skip("set ENCLAVE_LIVE=1 to provision disposable sandboxes")
	}
	for _, key := range keys {
		if os.Getenv(key) == "" {
			t.Skipf("%s is required for live checks", key)
		}
	}
}

func Cleanup(t *testing.T, remove func(context.Context) error) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		assert.NoError(t, remove(ctx))
	})
}

func CleanupSandbox(t *testing.T, p sandbox.Provider, ref sandbox.SandboxRef) {
	t.Helper()
	if ref.ID != "" {
		Cleanup(t, func(ctx context.Context) error { return p.Delete(ctx, ref) })
	}
}

func WaitRunning(t *testing.T, ctx context.Context, p sandbox.Provider, ref sandbox.SandboxRef) {
	t.Helper()
	require.Eventually(t, func() bool {
		status, err := p.Status(ctx, ref)
		return err == nil && status.State == sandbox.Running
	}, 90*time.Second, time.Second)
}

func RandomName(prefix string) string {
	return prefix + strings.ToLower(rand.Text())
}

func RecoveryOptions() sandbox.CreateOptions {
	return sandbox.CreateOptions{RequestID: RandomName("enclave-")}
}

// Live provisions two disposable sandboxes. Call it only with opt-in test
// credentials. opts must return fresh recovery inputs for every invocation.
func Live(t *testing.T, p sandbox.Provider, opts func() sandbox.CreateOptions) {
	t.Helper()
	for _, name := range []string{"one", "two"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			ref, err := p.Create(ctx, opts())
			CleanupSandbox(t, p, ref)
			require.NoError(t, err)
			raw, err := json.Marshal(ref)
			require.NoError(t, err)
			var saved sandbox.SandboxRef
			require.NoError(t, json.Unmarshal(raw, &saved))
			assert.Equal(t, ref, saved)
			status, err := p.Status(ctx, saved)
			require.NoError(t, err)
			if status.State == sandbox.Pending {
				WaitRunning(t, ctx, p, saved)
			}
			foreign := saved
			foreign.Provider += "-different"
			_, err = p.Status(ctx, foreign)
			assert.ErrorIs(t, err, sandbox.ErrInvalid)

			arg := "arg ; * $HOME\nsecond line"
			result, err := p.Exec(ctx, saved, sandbox.Command{Argv: []string{
				"sh", "-c", `printf '%s' "$1"; printf err >&2; exit 7`, "conformance", arg,
			}})
			require.NoError(t, err)
			require.Equal(t, new(7), result.ExitCode)
			assert.Equal(t, arg, string(result.Stdout))
			assert.Equal(t, "err", string(result.Stderr))

			if name == "one" {
				result, err = p.Exec(ctx, saved, sandbox.Command{Argv: []string{
					"sh", "-c", `head -c 1048577 /dev/zero | tr '\000' x; head -c 1048577 /dev/zero | tr '\000' y >&2`,
				}})
				require.NoError(t, err)
				require.Equal(t, new(0), result.ExitCode)
				assert.Len(t, result.Stdout, 1<<20)
				assert.Len(t, result.Stderr, 1<<20)
				assert.True(t, result.StdoutTruncated)
				assert.True(t, result.StderrTruncated)
			}

			payload := []byte{0, 0xff, 0xfe, 0x0a, 'x'}
			const file = "/tmp/enclave-conformance.bin"
			type nonSeekable struct{ io.Reader }
			require.NoError(t, p.WriteFile(ctx, saved, file, nonSeekable{bytes.NewReader(payload)}))
			assert.Equal(t, payload, ReadContents(t, ctx, p.ReadFile, saved, file))
			require.NoError(t, p.Delete(ctx, saved))
			require.NoError(t, p.Delete(ctx, saved))
			status, err = p.Status(ctx, saved)
			if err == nil {
				assert.Equal(t, sandbox.Stopped, status.State)
			} else {
				assert.ErrorIs(t, err, sandbox.ErrNotFound)
			}
		})
	}
}

// ReadContents fails the fixture on a transfer error and returns the exact bytes read.
func ReadContents(t *testing.T, ctx context.Context, read func(context.Context, sandbox.SandboxRef, string, io.Writer) error, ref sandbox.SandboxRef, path string) []byte {
	t.Helper()
	var got bytes.Buffer
	require.NoError(t, read(ctx, ref, path, &got))
	return got.Bytes()
}
