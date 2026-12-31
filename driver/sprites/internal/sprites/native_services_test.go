package sprites

import (
	"io"
	"testing"
	"testing/iotest"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceNative(t *testing.T) {
	client := spriteRoutes(t, lookupReply("sprite-1"), conformance.Exchange{
		Request:  "POST /v1/sprites/sprite-1/services/web/start",
		Response: `{"type":"service","action":"start","name":"web"}`,
	})
	stream, err := client.StartService(t.Context(), testRef(), "web")
	require.NoError(t, err)
	defer stream.Close()
	event, err := stream.Next()
	require.NoError(t, err)
	assert.Equal(t, "service", event.Type)
	_, err = stream.Next()
	assert.ErrorIs(t, err, io.EOF)
}

func TestServices(t *testing.T) {
	ref, ctx := testRef(), t.Context()
	c := verifiedRoutes(t,
		conformance.Exchange{Request: "PUT /v1/sprites/sprite-1/services/web", JSON: `{"process":{"argv":["serve"]},"endpoint":{"protocol":"http","port":80},"needs":["db"]}`, Response: `{"type":"sprite"}`},
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/services", Response: `{"data":{"web":{"process":{"argv":["serve"]}}}}`},
		conformance.Exchange{Request: "GET /v1/sprites/sprite-1/services/web", Response: `{"data":{"process":{"argv":["serve"]}}}`},
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/services/web/restart", Response: `{"type":"started"}`},
		conformance.Exchange{Request: "POST /v1/sprites/sprite-1/services/web/stop"},
		conformance.Exchange{Request: "DELETE /v1/sprites/sprite-1/services/web"})
	process := &ServiceProcess{Argv: []string{"serve"}}
	require.NoError(t, c.CreateService(ctx, ref, "web", Service{Process: process, Endpoint: &ServiceEndpoint{Protocol: "http", Port: 80}, Needs: []string{"db"}}))
	all, err := c.ListServices(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, process, all["web"].Process)
	service, err := c.GetService(ctx, ref, "web")
	require.NoError(t, err)
	assert.Equal(t, process, service.Process)
	restarted, err := c.RestartService(ctx, ref, "web")
	require.NoError(t, err)
	assert.NoError(t, restarted.Close())
	stopped, err := c.StopService(ctx, ref, "web")
	require.NoError(t, err)
	assert.NoError(t, stopped.Close())
	assert.NoError(t, c.DeleteService(ctx, ref, "web"))
}

func TestServiceLogs(t *testing.T) {
	for name, tc := range map[string]struct {
		log              string
		reader           io.Reader
		handlerErr, want error
		count            int
	}{
		"blank lines":     {log: " \n" + `{"data":"ready"}`, count: 1},
		"provider error":  {log: `{"type":"error"}`, want: sandbox.ErrUnknown},
		"bad json":        {log: "{", want: sandbox.ErrUnknown},
		"read failure":    {reader: iotest.ErrReader(io.ErrUnexpectedEOF), want: sandbox.ErrUnknown},
		"handler failure": {log: `{"data":"ready"}`, handlerErr: io.ErrClosedPipe, want: io.ErrClosedPipe, count: 1},
	} {
		t.Run(name, func(t *testing.T) {
			c := verifiedRoutes(t, conformance.Exchange{Request: "GET /v1/sprites/sprite-1/services/web/logs", Response: tc.log, ResponseBody: tc.reader})
			stream, err := c.GetServiceLogs(t.Context(), testRef(), "web")
			require.NoError(t, err)
			count := 0
			err = stream.ProcessAll(func(event *ServiceLogEvent) error {
				count++
				assert.Equal(t, "ready", event.Data)
				return tc.handlerErr
			})
			assert.ErrorIs(t, err, tc.want)
			assert.Equal(t, tc.count, count)
		})
	}
	for _, stream := range []*ServiceLogStream{nil, {}} {
		_, err := stream.Next()
		assert.ErrorIs(t, err, io.EOF)
		assert.NoError(t, stream.Close())
		assert.ErrorIs(t, stream.ProcessAll(nil), sandbox.ErrInvalid)
	}
}

func TestServiceGuards(t *testing.T) {
	process := &ServiceProcess{Argv: []string{"sh"}}
	for name, spec := range map[string]Service{
		"no command": {}, "bad argv": {Process: &ServiceProcess{Argv: []string{"sh", "\x00"}}},
		"blank":      {Process: &ServiceProcess{Argv: []string{" "}}},
		"dependency": {Process: process, Needs: []string{".."}},
		"zero port":  {Process: process, Endpoint: &ServiceEndpoint{}}, "high port": {Process: process, Endpoint: &ServiceEndpoint{Port: 65536}},
	} {
		t.Run(name, func(t *testing.T) {
			err := spriteRoutes(t).CreateService(t.Context(), testRef(), "web", spec)
			assert.ErrorIs(t, err, sandbox.ErrInvalid)
		})
	}
	assert.NoError(t, validateServiceSpec(Service{Process: process}))
	c := verifiedRoutes(t, conformance.Exchange{Request: "PUT /v1/sprites/sprite-1/services/web", Response: `{"type":"error"}`})
	assert.ErrorIs(t, c.CreateService(t.Context(), testRef(), "web", Service{Process: process}), sandbox.ErrUnknown)
	_, err := spriteRoutes(t).ServiceLogs(t.Context(), testRef(), "..")
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
}
