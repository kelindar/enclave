package munito

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/kelindar/enclave/internal/conformance"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestSSHCommandPreservesArguments(t *testing.T) {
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

func TestSSHProcess(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("loopback listener unavailable")
	}
	require.NoError(t, err)
	defer listener.Close()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(private)
	require.NoError(t, err)
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				sshConn, channels, requests, err := ssh.NewServerConn(conn, serverConfig)
				if err != nil {
					return
				}
				defer sshConn.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					channel, requests, err := incoming.Accept()
					if err != nil {
						return
					}
					go func() {
						defer channel.Close()
						for req := range requests {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							_ = req.Reply(true, nil)
							_, _ = io.WriteString(channel.Stderr(), "diagnostic\n")
							_, _ = io.Copy(channel, channel)
							_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{7}))
							return
						}
					}()
				}
			}()
		}
	}()
	fixture := func(hostKey string) *Client {
		response, err := json.Marshal(SSHInfo{Command: "ssh sbh_fixture@127.0.0.1", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, HostKey: hostKey})
		require.NoError(t, err)
		return testRoutes(t, conformance.Exchange{Request: "POST /sandboxes/demo/ssh/access", Response: string(response)})
	}
	ref := sandbox.SandboxRef{Provider: Provider, ID: "demo"}
	client := fixture(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))))
	process, err := client.OpenProcess(t.Context(), ref, sandbox.Command{Argv: []string{"cat"}})
	require.NoError(t, err)
	defer process.Close()
	stderr := make(chan []byte, 1)
	go func() { data, _ := io.ReadAll(process.Stderr()); stderr <- data }()
	_, err = io.WriteString(process.Stdin(), "hello")
	require.NoError(t, err)
	require.NoError(t, process.Stdin().Close())
	data, err := io.ReadAll(process.Stdout())
	require.NoError(t, err)
	require.Equal(t, "hello", string(data))
	require.Equal(t, "diagnostic\n", string(<-stderr))
	result, err := process.Wait()
	require.NoError(t, err)
	require.Equal(t, new(7), result.ExitCode)
	_, foreign, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	foreignSigner, err := ssh.NewSignerFromKey(foreign)
	require.NoError(t, err)
	client = fixture(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(foreignSigner.PublicKey()))))
	_, err = client.OpenProcess(t.Context(), ref, sandbox.Command{Argv: []string{"cat"}})
	require.ErrorIs(t, err, sandbox.ErrAuth)
}
