package munito

import (
	"cmp"
	"context"
	"io"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sandbox "github.com/kelindar/enclave/internal/driver"
	"golang.org/x/crypto/ssh"
)

var _ sandbox.ProcessOpener = (*Client)(nil)

// OpenProcess establishes a non-PTY SSH command using a provider-minted SSH
// username and the authenticated host key. No provider key reaches the VM.
func (c *Client) OpenProcess(ctx context.Context, ref sandbox.SandboxRef, cmd sandbox.Command) (sandbox.Process, error) {
	if err := sandbox.ValidateCommand(cmd); err != nil {
		return nil, err
	}
	access, err := c.CreateSSHAccess(ctx, ref, 600)
	if err != nil {
		return nil, err
	}
	host, user, port, err := sshDestination(access)
	if err != nil {
		return nil, err
	}
	hostKey := access.HostKey
	if hostKey == "" {
		info, err := c.GetSSH(ctx, ref)
		if err != nil {
			return nil, err
		}
		hostKey = info.HostKey
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(hostKey))
	if err != nil {
		return nil, sshFailure("verify Munito SSH host key", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	address := net.JoinHostPort(host, strconv.Itoa(port))
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	connection, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", address)
	if err != nil {
		return nil, sshFailure("connect Munito SSH", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	stopDial := context.AfterFunc(dialCtx, func() { _ = connection.Close() })
	defer stopDial()
	clientConn, channels, requests, err := ssh.NewClientConn(connection, address, &ssh.ClientConfig{User: user, HostKeyCallback: ssh.FixedHostKey(key)})
	if err != nil {
		_ = connection.Close()
		return nil, sshFailure("authenticate Munito SSH", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	client := ssh.NewClient(clientConn, channels, requests)
	session, err := client.NewSession()
	if err != nil {
		_ = client.Close()
		return nil, sshFailure("open Munito SSH session", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	input, err := session.StdinPipe()
	if err != nil {
		_ = client.Close()
		return nil, sshFailure("open Munito SSH stdin", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = client.Close()
		return nil, sshFailure("open Munito SSH stdout", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	stderr, err := session.StderrPipe()
	if err != nil {
		_ = client.Close()
		return nil, sshFailure("open Munito SSH stderr", sandbox.ErrTemporary, sandbox.NotDispatched, nil)
	}
	if err := session.Start(sshCommand(cmd)); err != nil {
		_ = client.Close()
		return nil, sshFailure("start Munito SSH command", sandbox.ErrUnknown, sandbox.Unknown, nil)
	}
	p := &sshProcess{client: client, stdin: input, stdout: stdout, stderr: stderr, done: make(chan struct{})}
	stop := context.AfterFunc(ctx, func() { _ = p.Close() })
	go func() {
		defer close(p.done)
		defer stop()
		defer p.Close()
		err := session.Wait()
		if err == nil {
			p.result.ExitCode = new(0)
			return
		}
		if exit, ok := err.(*ssh.ExitError); ok && exit.ExitStatus() >= 0 {
			p.result.ExitCode = new(exit.ExitStatus())
			return
		}
		p.err = sshFailure("wait for Munito SSH command", sandbox.ErrUnknown, sandbox.Unknown, nil)
	}()
	return p, nil
}

func sshDestination(info SSHInfo) (string, string, int, error) {
	host, user, port := info.Host, cmp.Or(info.Username, info.User), cmp.Or(info.Port, 22)
	if info.Command != "" {
		// The documented minted form is exactly "ssh username@host". Do
		// not execute arbitrary provider-returned shell commands.
		fields := strings.Fields(info.Command)
		if len(fields) != 2 || fields[0] != "ssh" {
			return "", "", 0, sshFailure("parse Munito SSH access", sandbox.ErrUnsupported, sandbox.NotDispatched, nil)
		}
		mintedUser, mintedHost, ok := strings.Cut(fields[1], "@")
		if !ok || mintedUser == "" || mintedHost == "" {
			return "", "", 0, sshFailure("parse Munito SSH access", sandbox.ErrInvalid, sandbox.NotDispatched, nil)
		}
		if host != "" && host != mintedHost {
			return "", "", 0, sshFailure("validate Munito SSH destination", sandbox.ErrAuth, sandbox.NotDispatched, nil)
		}
		host, user = mintedHost, mintedUser
	}
	if host == "" || user == "" || port < 1 || port > 65535 {
		return "", "", 0, sshFailure("validate Munito SSH access", sandbox.ErrAuth, sandbox.NotDispatched, nil)
	}
	return host, user, port, nil
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func sshCommand(cmd sandbox.Command) string {
	var parts []string
	if len(cmd.Env) != 0 {
		parts = append(parts, "env", "--")
		for _, key := range slices.Sorted(maps.Keys(cmd.Env)) {
			parts = append(parts, shellQuote(key+"="+cmd.Env[key]))
		}
	}
	for _, arg := range cmd.Argv {
		parts = append(parts, shellQuote(arg))
	}
	command := "exec " + strings.Join(parts, " ")
	if cmd.Dir != "" {
		command = "cd -- " + shellQuote(cmd.Dir) + " && " + command
	}
	return command
}

type sshProcess struct {
	client         *ssh.Client
	stdin          io.WriteCloser
	stdout, stderr io.Reader
	done           chan struct{}
	result         sandbox.Result
	err            error
	closeOnce      sync.Once
	closeErr       error
}

func (p *sshProcess) Stdin() io.WriteCloser         { return p.stdin }
func (p *sshProcess) Stdout() io.Reader             { return p.stdout }
func (p *sshProcess) Stderr() io.Reader             { return p.stderr }
func (p *sshProcess) Wait() (sandbox.Result, error) { <-p.done; return p.result, p.err }
func (p *sshProcess) Close() error {
	p.closeOnce.Do(func() { p.closeErr = p.client.Close() })
	return p.closeErr
}

func sshFailure(op string, kind error, outcome sandbox.Outcome, cause error) error {
	return &sandbox.Error{Op: op, Kind: kind, Outcome: outcome, Cause: cause}
}
