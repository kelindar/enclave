package main

import (
	"bytes"
	"github.com/stretchr/testify/require"
	"io"
	"testing"
	"time"
)

type readProbe struct {
	called chan struct{}
}

func (r readProbe) Read([]byte) (int, error) {
	close(r.called)
	return 0, io.EOF
}

func TestAgentStartup(t *testing.T) {
	called := make(chan struct{})
	connection, start := newAgentConnection(nil, bytes.NewBuffer(nil), readProbe{called: called})
	defer func() {
		start()
		<-connection.Done()
	}()

	select {
	case <-called:
		require.FailNow(t, "ACP reader started before connection initialization completed")
	case <-time.After(20 * time.Millisecond):
	}
	start()
	select {
	case <-called:
	case <-time.After(time.Second):
		require.FailNow(t, "ACP reader did not start after connection initialization")
	}
}
