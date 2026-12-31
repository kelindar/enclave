package munito

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestSSHArguments(t *testing.T) {
	value := "a 'quote'\n;$(echo unintended) * $HOME"
	command := sshCommand(sandbox.Command{Argv: []string{"printf", "%s", value}, Dir: "/tmp", Env: map[string]string{"A": "quote';"}})
	output, err := exec.Command("sh", "-c", command).Output()
	require.NoError(t, err)
	require.Equal(t, value, string(output))
}

func TestSSHDestination(t *testing.T) {
	host, user, port, err := sshDestination(SSHInfo{Command: "ssh sbh_test@ssh.munito.run"})
	require.NoError(t, err)
	require.Equal(t, "ssh.munito.run", host)
	require.Equal(t, "sbh_test", user)
	require.Equal(t, 22, port)
	_, _, _, err = sshDestination(SSHInfo{Command: "ssh -o StrictHostKeyChecking=no sbh_test@ssh.munito.run"})
	require.ErrorIs(t, err, sandbox.ErrUnsupported)
	_, _, _, err = sshDestination(SSHInfo{Command: "ssh sbh_test@foreign.invalid", Host: "ssh.munito.run"})
	require.ErrorIs(t, err, sandbox.ErrAuth)
}

const (
	echoCommand   = "echo"
	rejectCommand = "rejected"
	foreignHost   = "foreign"
)

func TestSSHProcess(t *testing.T) {
	for name, tc := range map[string]struct {
		want              *int
		startErr, waitErr error
	}{
		echoCommand:   {want: new(7)},
		"success":     {want: new(0)},
		"disconnect":  {waitErr: sandbox.ErrUnknown},
		"deny":        {startErr: sandbox.ErrTemporary},
		rejectCommand: {startErr: sandbox.ErrUnknown},
		foreignHost:   {startErr: sandbox.ErrAuth},
	} {
		t.Run(name, func(t *testing.T) {
			c := sshFixture(t, name)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			p, err := c.OpenProcess(ctx, fixtureRef, sandbox.Command{Argv: []string{"cat"}})
			if tc.startErr != nil {
				assert.ErrorIs(t, err, tc.startErr)
				assert.Nil(t, p)
				return
			}
			require.NoError(t, err)
			if name == echoCommand {
				_, err = io.WriteString(p.Stdin(), "hello")
				require.NoError(t, err)
				require.NoError(t, p.Stdin().Close())
				data, err := io.ReadAll(p.Stdout())
				require.NoError(t, err)
				assert.Equal(t, "hello", string(data))
				data, err = io.ReadAll(p.Stderr())
				require.NoError(t, err)
				assert.Equal(t, "diagnostic\n", string(data))
			}
			result, err := p.Wait()
			assert.ErrorIs(t, err, tc.waitErr)
			assert.Equal(t, tc.want, result.ExitCode)
		})
	}
}

func sshFixture(t *testing.T, mode string) *Client {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, listener.Close()) })
	signer := sshSigner(t)
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if !assert.NoError(t, err) {
			return
		}
		assert.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
		server, channels, requests, err := ssh.NewServerConn(conn, config)
		if mode == foreignHost {
			assert.Error(t, err)
			return
		}
		if !assert.NoError(t, err) {
			return
		}
		go ssh.DiscardRequests(requests)
		for ch := range channels {
			serveCommand(t, ch, mode)
		}
		assert.True(t, errors.Is(server.Wait(), io.EOF))
	}()
	t.Cleanup(func() {
		select {
		case <-done:
		case <-time.After(6 * time.Second):
			t.Error("SSH server did not stop")
		}
	})
	if mode == foreignHost {
		signer = sshSigner(t)
	}
	host, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	number, err := strconv.Atoi(port)
	require.NoError(t, err)
	response, err := json.Marshal(SSHInfo{Command: "ssh sbh_fixture@" + host, Host: host, Port: number, HostKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))})
	require.NoError(t, err)
	return testRoutes(t, conformance.Exchange{Request: sshAccess, Response: string(response)})
}

func sshSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)
	return signer
}

func serveCommand(t *testing.T, incoming ssh.NewChannel, mode string) {
	t.Helper()
	assert.Equal(t, "session", incoming.ChannelType())
	if mode == "deny" {
		assert.NoError(t, incoming.Reject(ssh.Prohibited, "disabled"))
		return
	}
	channel, requests, err := incoming.Accept()
	if !assert.NoError(t, err) {
		return
	}
	req := <-requests
	if !assert.NotNil(t, req) {
		return
	}
	assert.Equal(t, "exec", req.Type)
	assert.NoError(t, req.Reply(mode != rejectCommand, nil))
	if mode == rejectCommand {
		return
	}
	var code uint32
	if mode == echoCommand {
		_, err = io.WriteString(channel.Stderr(), "diagnostic\n")
		assert.NoError(t, err)
		_, err = io.Copy(channel, channel)
		assert.NoError(t, err)
		code = 7
	}
	if mode != "disconnect" {
		_, err = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
		assert.NoError(t, err)
	}
	assert.NoError(t, channel.Close())
}

const sshAccess = "POST /sandboxes/demo/ssh/access"

func TestSSHAccess(t *testing.T) {
	const noKey = `{"host":"127.0.0.1","username":"test"}`
	for name, tc := range map[string]struct {
		body string
		want error
	}{
		"missing separator": {`{"command":"ssh host"}`, sandbox.ErrInvalid},
		"no username":       {`{"command":"ssh @host"}`, sandbox.ErrInvalid},
		"no hostname":       {`{"command":"ssh user@"}`, sandbox.ErrInvalid},
		"invalid command":   {`{"command":"not-ssh u@h"}`, sandbox.ErrUnsupported},
		"missing host":      {`{"username":"u"}`, sandbox.ErrAuth},
		"missing user":      {`{"host":"h"}`, sandbox.ErrAuth},
		"negative port":     {`{"host":"h","user":"u","port":-1}`, sandbox.ErrAuth},
		"high port":         {`{"host":"h","user":"u","port":65536}`, sandbox.ErrAuth},
	} {
		t.Run(name, func(t *testing.T) {
			c := testRoutes(t, conformance.Exchange{Request: sshAccess, Response: tc.body})
			_, err := c.OpenProcess(t.Context(), fixtureRef, sandbox.Command{Argv: []string{"cat"}})
			assert.ErrorIs(t, err, tc.want)
		})
	}
	c := testRoutes(t,
		conformance.Exchange{Request: sshAccess, Status: 403},
		conformance.Exchange{Request: sshAccess, Response: noKey}, conformance.Exchange{Request: "GET /sandboxes/demo/ssh", Status: 404},
		conformance.Exchange{Request: sshAccess, Response: noKey}, conformance.Exchange{Request: "GET /sandboxes/demo/ssh", Response: "{}"})
	_, err := c.OpenProcess(t.Context(), fixtureRef, sandbox.Command{})
	assert.ErrorIs(t, err, sandbox.ErrInvalid)
	for _, want := range []error{sandbox.ErrAuth, sandbox.ErrNotFound, sandbox.ErrAuth} {
		_, err = c.OpenProcess(t.Context(), fixtureRef, sandbox.Command{Argv: []string{"cat"}})
		assert.ErrorIs(t, err, want)
	}
}

func TestSSHPipes(t *testing.T) {
	for name, session := range map[string]*ssh.Session{
		"stdin": {Stdin: strings.NewReader("")}, "stdout": {Stdout: io.Discard}, "stderr": {Stderr: io.Discard},
	} {
		t.Run(name, func(t *testing.T) {
			closed := false
			_, err := startSSH(t.Context(), session, func() error { closed = true; return nil }, sandbox.Command{Argv: []string{"cat"}})
			assert.ErrorIs(t, err, sandbox.ErrTemporary)
			assert.ErrorContains(t, err, name)
			assert.True(t, closed)
		})
	}
}

func TestDialCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	key := string(ssh.MarshalAuthorizedKey(sshSigner(t).PublicKey()))
	body, err := json.Marshal(SSHInfo{Host: "127.0.0.1", User: "test", HostKey: key})
	require.NoError(t, err)
	c := testRoutes(t, conformance.Exchange{Request: sshAccess, Response: string(body), Check: func(*http.Request) { cancel() }})
	_, err = c.OpenProcess(ctx, fixtureRef, sandbox.Command{Argv: []string{"cat"}})
	assert.ErrorIs(t, err, sandbox.ErrTemporary)
}
