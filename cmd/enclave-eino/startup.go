package main

import (
	"io"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// ACP starts reading in its constructor. Publish both connection pointers
// before allowing the first request to run.
func newWorker(output io.Writer, input io.Reader) (*worker, func()) {
	ready := make(chan struct{})
	w := &worker{sessions: make(map[acp.SessionId]*session)}
	w.peer = acp.NewAgentSideConnection(w, output, gatedReader{ready: ready, source: input})
	return w, sync.OnceFunc(func() { close(ready) })
}

type gatedReader struct {
	ready  <-chan struct{}
	source io.Reader
}

func (r gatedReader) Read(p []byte) (int, error) {
	<-r.ready
	return r.source.Read(p)
}
