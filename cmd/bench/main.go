// Command bench measures SDK calls through the Cloudflare driver without a network.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/kelindar/bench"
	"github.com/kelindar/enclave"
	"github.com/kelindar/enclave/agent"
	"github.com/kelindar/enclave/driver/cloudflare"
)

func main() { run() }

func run(opts ...bench.Option) {
	ctx := context.Background()
	data := bytes.Repeat([]byte("x"), 4096)
	provider := cloudflare.New("https://bridge.invalid", "fixture", cloudflare.WithHTTPClient(&http.Client{Transport: bridge(data)}))
	box, err := enclave.Create(ctx, provider)
	check(err)
	defer func() { check(box.Close()) }()
	bench.Run(func(b *bench.B) {
		b.Run("Create+Close", func(int) {
			temp, err := enclave.Create(ctx, provider)
			check(err)
			check(temp.Close())
		})
		b.Run("Open", func(int) {
			handle, err := enclave.Open(ctx, provider, box.Ref())
			check(err)
			check(handle.Close())
		})
		b.Run("Run", func(int) {
			out, err := box.Run(ctx, "echo ok")
			check(err)
			if string(out) != "ok\n" {
				panic("unexpected command output")
			}
		})
		b.Run("Write/4KiB", func(int) { check(box.Write(ctx, "/tmp/file", data)) })
		b.Run("Read/4KiB", func(int) {
			out, err := box.Read(ctx, "/tmp/file")
			check(err)
			if len(out) != len(data) {
				panic("unexpected file size")
			}
		})
		b.Run("agent.Create+Close", func(int) {
			session, err := agent.Create(box)
			check(err)
			check(session.Close())
		})
	}, opts...)
}

func check(err error) {
	if err != nil {
		panic(err)
	}
}

type bridge []byte

func (data bridge) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		defer req.Body.Close()
		_, err := io.Copy(io.Discard, req.Body)
		if err != nil {
			return nil, err
		}
	}
	path := req.URL.Path
	var body io.Reader
	switch {
	case path == "/v1/capabilities":
		body = strings.NewReader(`{"version":1}`)
	case req.Method == "GET" && strings.HasSuffix(path, "/files"):
		body = bytes.NewReader(data)
	case req.Method == "GET":
		body = strings.NewReader(`{"state":"running"}`)
	case strings.HasSuffix(path, "/exec"):
		body = strings.NewReader(`{"type":"stdout","data":"b2sK"}
{"type":"exit","result":{"exit_code":0}}
`)
	case req.Method == "PUT" || req.Method == "DELETE":
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
	default:
		return nil, fmt.Errorf("unexpected request %s %s", req.Method, path)
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
}
