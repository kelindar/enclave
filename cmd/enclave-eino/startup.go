package main

import (
	"io"
	"sync"

	acp "github.com/coder/acp-go-sdk"
)

// newAgentConnection prevents the ACP reader from dispatching a request while
// NewAgentSideConnection is still assigning its internal connection pointer.
func newAgentConnection(agent acp.Agent, output io.Writer, input io.Reader) (*acp.AgentSideConnection, func()) {
	ready := make(chan struct{})
	connection := acp.NewAgentSideConnection(agent, output, gatedReader{ready: ready, source: input})
	var once sync.Once
	return connection, func() { once.Do(func() { close(ready) }) }
}

type gatedReader struct {
	ready  <-chan struct{}
	source io.Reader
}

func (r gatedReader) Read(p []byte) (int, error) {
	<-r.ready
	return r.source.Read(p)
}
