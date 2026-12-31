package main

import "os"

func main() {
	w, start := newWorker(os.Stdout, os.Stdin)
	start()
	<-w.peer.Done()
	w.close()
}
