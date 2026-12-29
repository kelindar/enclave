package main

import (
	"os"
)

func main() {
	w := &worker{sessions: make(map[string]*session)}
	conn, start := newAgentConnection(w, os.Stdout, os.Stdin)
	w.peer.Store(conn)
	start()
	<-conn.Done()
	w.close()
}
