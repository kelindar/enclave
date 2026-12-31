package main

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
	w, start := newWorker(bytes.NewBuffer(nil), readProbe{called: called})
	defer func() {
		start()
		<-w.peer.Done()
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
