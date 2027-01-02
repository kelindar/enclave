package sprites_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/sprites"
	native "github.com/kelindar/enclave/driver/sprites/internal/sprites"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	providerName = "sprites"
	childName    = "child"
	getChild     = "GET /v1/sprites/" + childName
)

func ExampleCheckpoint() {
	provider := sprites.New(os.Getenv("SPRITES_TOKEN"))
	box, err := enclave.Create(context.Background(), provider,
		enclave.WithTemplate(sprites.Checkpoint("base", "v1")))
	if err != nil {
		// Reconcile any partial reference before another attempt.
		return
	}
	fmt.Println(box.Ref())
	if err := box.Close(); err != nil {
		fmt.Println(err)
	}
}

func TestInvalidName(t *testing.T) {
	_, err := driver.Create(t.Context(), sprites.New("fixture"), "invalid/name")
	assert.ErrorIs(t, err, driver.ErrInvalid)
}

func TestEndpoint(t *testing.T) {
	client := &http.Client{Transport: conformance.HTTP(t, nil, conformance.Exchange{
		Request: "POST /v1/sprites", Response: `{"id":"sprite1","name":"fixture"}`,
		Check: func(r *http.Request) { require.Equal(t, "fixture.example", r.URL.Host) },
	})}
	provider := sprites.New("token", sprites.WithHTTPClient(client), sprites.WithEndpoint("https://fixture.example"))
	ref, err := driver.Create(t.Context(), provider, "fixture")
	require.NoError(t, err)
	require.Equal(t, "sprite1", ref.ID)
}

func forkProvider(t *testing.T, calls *[]string) enclave.Provider {
	t.Helper()
	var name string
	transport := conformance.Transport(func(r *http.Request) (*http.Response, error) {
		*calls = append(*calls, r.Method+" "+r.URL.RequestURI())
		assert.Equal(t, "fixture.example", r.Host)
		assert.Equal(t, "Bearer token", r.Header.Get("Authorization"))
		assert.Equal(t, "2026-12-01", r.Header.Get("Sprites-Api-Version"))
		if r.Method == http.MethodPost {
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
			var body map[string]string
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			name = body["new_sprite_name"]
			assert.Equal(t, map[string]string{"id": "v1/opaque", "new_sprite_name": name}, body)
		}
		record := fmt.Sprintf(`{"id":"child-id","name":%q}`, name)
		if r.Method == http.MethodPost {
			record = `{"type":"info"}` + "\n" + `{"type":"fork","sprite":` + record + `}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.OneByteReader(strings.NewReader(record)))}, nil
	})
	return sprites.New("token", sprites.WithHTTPClient(&http.Client{Transport: transport}), sprites.WithEndpoint("https://fixture.example"))
}

func TestCheckpointFork(t *testing.T) {
	for _, remove := range []bool{false, true} {
		t.Run(fmt.Sprint("delete=", remove), func(t *testing.T) {
			var calls []string
			p := forkProvider(t, &calls)
			opts := []enclave.Option{enclave.WithName(childName), enclave.WithTemplate(sprites.Checkpoint("template", "v1/opaque"))}
			if remove {
				opts = append(opts, enclave.WithDeleteOnClose(true))
			}
			box, err := enclave.Create(t.Context(), p, opts...)
			require.NoError(t, err)
			assert.Equal(t, enclave.Ref{Provider: providerName, ID: "child-id", Name: childName}, box.Ref())
			assert.NoError(t, box.Close())
			want := []string{"POST /v1/sprites/template/fork", getChild}
			if remove {
				want = append(want, "DELETE /v1/sprites/child")
			} else {
				reopened, err := enclave.Open(t.Context(), p, box.Ref())
				require.NoError(t, err)
				assert.NoError(t, reopened.Close())
			}
			assert.Equal(t, want, calls)
		})
	}
}

func TestTemporaryFork(t *testing.T) {
	for _, keep := range []bool{false, true} {
		var calls []string
		opts := []enclave.Option{enclave.WithTemplate(sprites.Checkpoint("template", "v1/opaque"))}
		if keep {
			opts = append(opts, enclave.WithDeleteOnClose(false))
		}
		box, err := enclave.Create(t.Context(), forkProvider(t, &calls), opts...)
		require.NoError(t, err)
		name := box.Ref().Name
		assert.Regexp(t, "^enclave-[0-9a-f]{24}$", name)
		assert.NoError(t, box.Close())
		assert.NoError(t, box.Close())
		want := []string{"POST /v1/sprites/template/fork"}
		if !keep {
			want = append(want, "GET /v1/sprites/"+name, "DELETE /v1/sprites/"+name)
		}
		assert.Equal(t, want, calls)
	}
}

func TestConcurrentForks(t *testing.T) {
	transport := conformance.Transport(func(r *http.Request) (*http.Response, error) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		assert.Equal(t, "POST /v1/sprites/base/fork", r.Method+" "+r.URL.Path)
		assert.Equal(t, "2026-12-01", r.Header.Get("Sprites-Api-Version"))
		name := body["new_sprite_name"]
		assert.Equal(t, map[string]string{"id": "seed-" + name, "new_sprite_name": name}, body)
		payload := fmt.Sprintf(`{"type":"fork","sprite":{"id":"id-%s","name":%q}}`, name, name)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	p := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: transport}))
	for _, name := range []string{"a", "b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box, err := enclave.Create(t.Context(), p, enclave.WithName(name), enclave.WithTemplate(sprites.Checkpoint("base", "seed-"+name)))
			require.NoError(t, err)
			assert.Equal(t, enclave.Ref{Provider: providerName, ID: "id-" + name, Name: name}, box.Ref())
			assert.NoError(t, box.Close())
		})
	}
}

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(sprites.New("fixture", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}

func TestAllowDomains(t *testing.T) {
	const record = `{"id":"s1","name":"demo"}`
	client := &http.Client{Transport: conformance.HTTP(t, nil,
		conformance.Exchange{Request: "POST /v1/sprites", Response: record},
		conformance.Exchange{Request: "GET /v1/sprites/demo", Response: record},
		conformance.Exchange{Request: "POST /v1/sprites/demo/policy/network", JSON: `{"rules":[{"domain":"a.example","action":"allow"},{"domain":"b.example","action":"allow"}]}`})}
	ctx := t.Context()
	box, err := enclave.Create(ctx, sprites.New("key", sprites.WithHTTPClient(client)), enclave.WithName("demo"))
	require.NoError(t, err)
	hosts := []string{"a.example", "b.example"}
	assert.NoError(t, sprites.AllowDomains(ctx, box, hosts))
	assert.ErrorIs(t, sprites.AllowDomains(ctx, box, nil), driver.ErrInvalid)
	assert.ErrorIs(t, sprites.AllowDomains(ctx, nil, hosts), driver.ErrInvalid)
	assert.ErrorIs(t, sprites.AllowDomains(ctx, &enclave.Sandbox{}, hosts), driver.ErrUnsupported)
	assert.NoError(t, box.Close())
}

func TestInvalidCheckpoint(t *testing.T) {
	fork := enclave.WithTemplate(sprites.Checkpoint("base", "v1"))
	for name, opts := range map[string][]enclave.Option{
		"blank":           {enclave.WithTemplate(sprites.Checkpoint(" ", "v1"))},
		"path":            {enclave.WithTemplate(sprites.Checkpoint("../base", "v1"))},
		"empty":           {enclave.WithTemplate(sprites.Checkpoint("base", ""))},
		"whitespace ID":   {enclave.WithTemplate(sprites.Checkpoint("base", "  "))},
		"encoding":        {enclave.WithTemplate(sprites.Checkpoint("base", "\xff"))},
		"source encoding": {enclave.WithTemplate(sprites.Checkpoint("\xff", "v1"))},
		"child encoding":  {fork, enclave.WithName("\xff")},
		"duplicate":       {fork, fork},
		"source":          {fork, enclave.WithName(" base ")},
		"destination":     {fork, enclave.WithName("../child")},
		"timeout":         {fork, enclave.WithSandboxIdleTimeout(time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			p := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil)}))
			box, err := enclave.Create(t.Context(), p, opts...)
			assert.Nil(t, box)
			var failure *enclave.Error
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, driver.NotDispatched, failure.Outcome)
		})
	}
}

func TestForkRecovery(t *testing.T) {
	ctx := t.Context()
	for _, failure := range []error{io.ErrUnexpectedEOF, context.Canceled} {
		t.Run(failure.Error(), func(t *testing.T) {
			attempt, cancel := context.WithCancel(ctx)
			defer cancel()
			post := conformance.Exchange{Request: "POST /v1/sprites/base/fork", Err: failure, Check: func(r *http.Request) {
				assert.Nil(t, r.GetBody)
				if errors.Is(failure, context.Canceled) {
					cancel()
					assert.ErrorIs(t, r.Context().Err(), context.Canceled)
				}
			}}
			p := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil, post)}))
			box, err := enclave.Create(attempt, p, enclave.WithTemplate(sprites.Checkpoint("base", "v1")), enclave.WithName(childName), enclave.WithDeleteOnClose(true))
			assert.ErrorIs(t, err, driver.ErrUnknown)
			assert.ErrorIs(t, err, failure)
			require.NotNil(t, box)
			assert.Equal(t, enclave.Ref{Provider: providerName, Name: childName}, box.Ref())
			assert.NoError(t, box.Close())
			assert.ErrorIs(t, box.Delete(ctx), driver.ErrInvalid)

			get := conformance.Exchange{Request: getChild, Response: `{"name":"child","id":"c1"}`}
			fresh := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil, get, get)}))
			ref, err := sprites.ResolveName(ctx, fresh, box.Ref().Name)
			require.NoError(t, err)
			assert.Equal(t, enclave.Ref{Provider: providerName, Name: childName, ID: "c1"}, ref)
			reopened, err := enclave.Open(ctx, fresh, ref)
			require.NoError(t, err)
			assert.NoError(t, reopened.Close())
		})
	}
}

func TestResolveMiss(t *testing.T) {
	_, err := sprites.ResolveName(t.Context(), sprites.New("key", nil), childName)
	assert.ErrorIs(t, err, driver.ErrInvalid)
	for _, reply := range []conformance.Exchange{
		{Request: getChild, Status: 404},
		{Request: getChild, Response: `{"name":"base","id":"s"}`},
		{Request: getChild, Response: `{"name":"child"}`},
	} {
		p := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil, reply)}))
		ref, err := sprites.ResolveName(t.Context(), p, childName)
		assert.Error(t, err)
		assert.Empty(t, ref.ID)
	}
}

// A lost fork response and an accepted delete can both precede visibility in lookups.
func waitForFork(ctx context.Context, p enclave.Provider, name string, present bool) (enclave.Ref, error) {
	for {
		ref, err := sprites.ResolveName(ctx, p, name)
		if err != nil && !errors.Is(err, driver.ErrNotFound) {
			return enclave.Ref{}, err
		}
		if (err == nil) == present {
			return ref, nil
		}
		select {
		case <-ctx.Done():
			return enclave.Ref{}, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func deleteFork(ctx context.Context, p enclave.Provider, name string, box *enclave.Sandbox, createErr error) error {
	if createErr != nil {
		if !errors.Is(createErr, driver.ErrUnknown) {
			return nil
		}
		ref, err := waitForFork(ctx, p, name, true)
		if err != nil {
			return err
		}
		box, err = enclave.Open(ctx, p, ref)
		if err != nil {
			return err
		}
	}
	if box == nil || box.Ref().Name != name || box.Ref().ID == "" {
		return driver.ErrStale
	}
	if err := box.Delete(ctx); err != nil {
		return err
	}
	_, err := waitForFork(ctx, p, name, false)
	return err
}

func TestForkCleanup(t *testing.T) {
	get := conformance.Exchange{Request: getChild, Response: `{"name":"child","id":"c1"}`}
	changed := conformance.Exchange{Request: get.Request, Response: `{"name":"child","id":"replacement"}`}
	miss := conformance.Exchange{Request: get.Request, Status: 404}
	for _, tc := range []struct {
		name      string
		createErr error
		steps     []conformance.Exchange
		want      error
	}{
		{"rejected", driver.ErrConflict, nil, nil},
		{"lost response", driver.ErrUnknown, []conformance.Exchange{get, get, get, {Request: "DELETE /v1/sprites/child"}, miss}, nil},
		{"wrong name", driver.ErrUnknown, []conformance.Exchange{{Request: get.Request, Response: `{"name":"base","id":"s1"}`}}, driver.ErrStale},
		{"replaced", driver.ErrUnknown, []conformance.Exchange{get, get, changed}, driver.ErrStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := sprites.New("key", sprites.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil, tc.steps...)}))
			assert.ErrorIs(t, deleteFork(t.Context(), p, childName, nil, tc.createErr), tc.want)
		})
	}
}

// TestLiveCheckpoint provisions two children from a caller-prepared checkpoint.
// It is opt-in because it creates billable Sprites and requires a preinstalled worker.
func TestLiveCheckpoint(t *testing.T) {
	conformance.RequireLive(t, "SPRITES_TOKEN", "ENCLAVE_SPRITES_CHECKPOINT_SOURCE", "ENCLAVE_SPRITES_CHECKPOINT_ID", "ENCLAVE_SPRITES_WORKER_ARGV")

	var workerArgv []string
	require.NoError(t, json.Unmarshal([]byte(os.Getenv("ENCLAVE_SPRITES_WORKER_ARGV")), &workerArgv))
	require.NotEmpty(t, workerArgv)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	provider := sprites.New(os.Getenv("SPRITES_TOKEN"))
	template := sprites.Checkpoint(os.Getenv("ENCLAVE_SPRITES_CHECKPOINT_SOURCE"), os.Getenv("ENCLAVE_SPRITES_CHECKPOINT_ID"))

	create := func() *enclave.Sandbox {
		name, err := native.NewName("enclave-checkpoint")
		require.NoError(t, err)
		t.Logf("fork destination %s", name)
		var box *enclave.Sandbox
		var createErr error
		conformance.Cleanup(t, func(cleanup context.Context) error {
			if err := deleteFork(cleanup, provider, name, box, createErr); err != nil {
				return fmt.Errorf("clean up fork %s: %w", name, err)
			}
			return nil
		})
		box, createErr = enclave.Create(ctx, provider, enclave.WithName(name), enclave.WithTemplate(template))
		require.NoError(t, createErr)
		return box
	}
	first, second := create(), create()
	require.NotEqual(t, first.Ref().ID, second.Ref().ID)

	worker, err := first.Start(ctx, enclave.Command{Argv: workerArgv})
	require.NoError(t, err)
	defer func() { assert.NoError(t, worker.Close()) }()
	checkWorker(t, worker)

	marker := "/tmp/" + first.Ref().Name
	value := []byte("created in checkpoint child A\n")
	require.NoError(t, first.Write(ctx, marker, value))
	_, err = second.Read(ctx, marker)
	assert.ErrorIs(t, err, driver.ErrNotFound)

	reopened, err := enclave.Open(ctx, provider, first.Ref())
	require.NoError(t, err)
	defer func() { assert.NoError(t, reopened.Close()) }()
	got, err := reopened.Read(ctx, marker)
	require.NoError(t, err)
	assert.Equal(t, value, got)
}

func checkWorker(t *testing.T, worker *enclave.Process) {
	t.Helper()
	go io.Copy(io.Discard, worker.Stderr) //nolint:errcheck // Closing the worker interrupts this drain.
	_, err := io.WriteString(worker.Stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{}}}`+"\n")
	require.NoError(t, err)
	var reply struct {
		ID     int `json:"id"`
		Result struct {
			Version int `json:"protocolVersion"`
		} `json:"result"`
	}
	require.NoError(t, json.NewDecoder(io.LimitReader(worker.Stdout, 1<<20)).Decode(&reply))
	require.Equal(t, 1, reply.ID)
	require.Equal(t, 1, reply.Result.Version)
	require.NoError(t, worker.Stdin.Close())
}
