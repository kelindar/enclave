package munito_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/driver/munito"
	"github.com/kelindar/enclave/internal/conformance"
	driver "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOffline(t *testing.T) {
	requestName, want := "override", "other"
	conformance.Serve(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, want, body["template"])
		assert.Equal(t, false, body["internet"])
		assert.Equal(t, true, body["persistent"])
		assert.Equal(t, "fixture.example", r.URL.Host)
		assert.Equal(t, requestName, r.Header.Get("Idempotency-Key"))
		_, _ = w.Write([]byte(`{"id":"sbx_1","status":"running"}`))
	})
	p := munito.New("key", munito.WithHTTPClient(&http.Client{}), munito.WithEndpoint("https://fixture.example"), munito.WithTemplate("go"), munito.WithOffline(), munito.WithPersistent())
	box, err := enclave.Create(t.Context(), p, enclave.WithName(requestName), enclave.WithTemplate(munito.Template(want)))
	require.NoError(t, err)
	assert.NoError(t, box.Close())
	requestName, want = "build", "go"
	ref, err := driver.Create(t.Context(), p, "build")
	require.NoError(t, err)
	require.Equal(t, "sbx_1", ref.ID)
}

func TestNilOption(t *testing.T) {
	_, err := driver.Bind(munito.New("key", nil))
	require.ErrorIs(t, err, driver.ErrInvalid)
}

func TestInvalidTemplate(t *testing.T) {
	client := munito.WithHTTPClient(&http.Client{Transport: conformance.HTTP(t, nil)})
	p := munito.New("key", client, munito.WithTemplate("base"))
	for _, value := range []string{"", " ", "bad\x00name", "\xff"} {
		box, err := enclave.Create(t.Context(), p, enclave.WithTemplate(munito.Template(value)))
		assert.Nil(t, box)
		assert.ErrorIs(t, err, driver.ErrInvalid)
		box, err = enclave.Create(t.Context(), munito.New("key", client, munito.WithTemplate(value)))
		assert.Nil(t, box)
		assert.ErrorIs(t, err, driver.ErrInvalid)
	}
}
