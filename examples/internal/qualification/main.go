package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/agent"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
	"github.com/kelindar/enclave/internal/qualification/demo"
)

type options struct {
	providerName, cwd, file   string
	idle, cancelAfter         time.Duration
	remove, deleteAfter, chat bool
	prompts                   []string
}

func main() { demo.ExitOnError(run(flag.CommandLine, os.Args[1:])) }

func run(fs *flag.FlagSet, args []string) error {
	var o options
	fs.BoolVar(&o.chat, "chat", false, "talk to one sandbox until /exit or EOF")
	fs.StringVar(&o.providerName, "provider", "sprites", "sandbox provider")
	fs.StringVar(&o.cwd, "cwd", "/tmp", "absolute remote working directory")
	fs.StringVar(&o.file, "session-file", "", "optional file to save and resume a conversation")
	fs.BoolVar(&o.remove, "delete", false, "delete the saved sandbox")
	fs.DurationVar(&o.idle, "idle-timeout", 2*time.Minute, "retain healthy ACP processes between prompts; zero disables reuse")
	fs.DurationVar(&o.cancelAfter, "cancel-after", 0, "cancel the last turn after session readiness")
	fs.BoolVar(&o.deleteAfter, "delete-after", false, "delete the sandbox after successful turns")
	if err := fs.Parse(args); err != nil {
		return err
	}
	o.prompts = fs.Args()
	if o.chat && (o.remove || o.cancelAfter != 0 || len(o.prompts) != 0) {
		return errors.New("use -chat without prompt arguments, -delete or -cancel-after")
	}
	if !o.chat && !o.remove && len(o.prompts) == 0 {
		return errors.New("use -chat, supply prompt arguments, or use -delete")
	}
	env, err := demo.LoadEnv()
	if err != nil {
		return err
	}
	return o.run(env)
}

func (o options) load(state *savedState) error {
	if o.file == "" {
		if o.remove {
			return errors.New("-delete requires -session-file")
		}
		return nil
	}
	data, err := os.ReadFile(o.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return loadState(data, state)
}

func (o options) run(env demo.Env) (err error) {
	provider, provision, err := providerClient(o.providerName, env)
	if err != nil {
		return err
	}
	var state savedState
	if err := o.load(&state); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if !o.chat {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
	}
	if state.Pending != nil {
		if err := state.recoverCreation(ctx, o.providerName, provider, o.file); err != nil {
			return err
		}
		return fmt.Errorf("recovered sandbox %s without replaying any prompt; verify it and use -delete to clean it up", state.Session.Sandbox.ID)
	}
	if o.remove {
		return o.delete(ctx, provider, state.Session.Sandbox)
	}
	launch, err := o.launch(env)
	if err != nil {
		return err
	}
	if o.file != "" {
		provision = state.trackCreation(o.file, o.providerName, provider, provision)
	}
	client, err := agent.New(provider, agent.Config{Cwd: o.cwd, Launch: launch, Provision: provision, MinimumTokenValidity: time.Minute, ProcessIdleTimeout: o.idle})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, client.Close()) }()
	request, err := state.request(env)
	if err != nil {
		return err
	}
	next := promptBuilder(request, env, o.providerName, state.Session.Sandbox.ID != "")
	return o.execute(ctx, client, &state, next)
}

func (o options) delete(ctx context.Context, provider sandbox.Provider, ref sandbox.SandboxRef) error {
	if ref.ID == "" {
		return errors.New("no sandbox reference in session file")
	}
	if err := provider.Delete(ctx, ref); err != nil {
		return err
	}
	return os.Remove(o.file)
}

func (o options) launch(env demo.Env) (agent.Launch, error) {
	var argv []string
	if raw := env.Get("ENCLAVE_AGENT_ARGV"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &argv); err != nil || len(argv) == 0 {
			return agent.Launch{}, errors.New("set ENCLAVE_AGENT_ARGV to a JSON array for the installed Eino ACP worker")
		}
		return agent.EinoLaunch(sandbox.Command{Argv: argv, Dir: o.cwd}), nil
	}

	if !o.chat {
		return agent.Launch{}, errors.New("set ENCLAVE_AGENT_ARGV for batch prompts or use -chat to install the worker automatically")
	}
	if env.Get("ENCLAVE_AGENT_MODEL") == "" || env.Get("ENCLAVE_AGENT_MODEL_URL") == "" {
		return agent.Launch{}, errors.New("set ENCLAVE_AGENT_MODEL and ENCLAVE_AGENT_MODEL_URL in .env for the sandbox worker")
	}
	return uploadWorker(o.cwd), nil
}

func (state *savedState) request(env demo.Env) (agent.Request, error) {
	request := agent.Request{
		Settings: agent.EinoSettings{
			Instructions: env.Get("ENCLAVE_AGENT_INSTRUCTIONS"),
			LocalTools:   strings.Fields(env.Get("ENCLAVE_AGENT_LOCAL_TOOLS")),
		},
	}
	if state.Session.Sandbox.ID != "" {
		if state.Session.SessionID == "" {
			return request, errors.New("the saved sandbox has no agent session; use -delete to clean it up")
		}
	} else {
		request.Create.RequestID = demo.Name()
		fmt.Fprintf(os.Stderr, "Sandbox creation recovery name: %s\n", request.Create.RequestID)
	}
	var err error
	request.Model.Name = env.Get("ENCLAVE_AGENT_MODEL")
	request.Model.BaseURL = env.Get("ENCLAVE_AGENT_MODEL_URL")
	request.Model.Auth, err = endpointCredential(env, "ENCLAVE_AGENT_MODEL")
	if err != nil {
		return request, err
	}
	if url := env.Get("ENCLAVE_AGENT_MCP_URL"); url != "" {
		auth, err := endpointCredential(env, "ENCLAVE_AGENT_MCP")
		if err != nil {
			return request, err
		}
		request.MCPServers = []agent.MCPServer{{Server: acp.McpServer{Http: &acp.McpServerHttpInline{Type: "http", Name: "application", Url: url}}, Auth: auth}}
	}
	if url := env.Get("ENCLAVE_AGENT_OUTBOUND_URL"); url != "" {
		auth, err := endpointCredential(env, "ENCLAVE_AGENT_OUTBOUND")
		if err != nil {
			return request, err
		}
		auth.URL, auth.Delivery = url, agent.External
		request.Outbound = []agent.EndpointCredential{auth}
	}
	return request, nil
}

func (o options) execute(ctx context.Context, client *agent.Client, state *savedState, next func(int, string) (agent.Request, error)) error {
	var ref agent.SessionRef
	var err error
	if o.chat {
		defer context.AfterFunc(ctx, func() { _ = os.Stdin.Close() })()
		ref, err = chatLoop(ctx, client, state, next, o.file, os.Stdin)
	} else {
		requests := make([]agent.Request, 0, len(o.prompts))
		for i, prompt := range o.prompts {
			req, err := next(i, prompt)
			if err != nil {
				return err
			}
			requests = append(requests, req)
		}
		ref, err = runPrompts(ctx, client, state, requests, o.file, o.cancelAfter)
	}
	if err != nil {
		return err
	}
	if o.deleteAfter || o.file == "" {
		return state.cleanup(ctx, ref, o.file, o.deleteAfter, client.DeleteSandbox)
	}
	return nil
}

func (s savedState) cleanup(ctx context.Context, ref agent.SessionRef, file string, deleteAfter bool, remove func(context.Context, sandbox.SandboxRef) error) error {
	if ref.Sandbox.ID == "" {
		return nil
	}

	if deleteAfter && s.incomplete {
		return fmt.Errorf("incomplete turn; kept sandbox %s", ref.Sandbox.ID)
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err := remove(cleanup, ref.Sandbox); err != nil {
		return fmt.Errorf("delete sandbox %s: %w", ref.Sandbox.ID, err)
	}
	if file != "" {
		return os.Remove(file)
	}
	return nil
}

func promptBuilder(request agent.Request, env demo.Env, providerName string, resuming bool) func(int, string) (agent.Request, error) {
	return func(i int, prompt string) (agent.Request, error) {
		var err error
		request.TurnID = demo.Name()
		request.Input = []acp.ContentBlock{acp.TextBlock(prompt)}
		if uri := env.Get("ENCLAVE_AGENT_MCP_RESOURCE_URI"); i == 0 && uri != "" {
			request.Input = append(request.Input, acp.ResourceLinkBlock("attachment", uri))
		}
		if providerName == "upstash" && (i > 0 || resuming) {
			request.Outbound = nil // Attached headers are immutable after creation.
		}
		if i == 2 {
			if env.Get("ENCLAVE_AGENT_NEXT_OUTBOUND_TOKEN") != "" {
				if providerName == "upstash" || len(request.Outbound) == 0 {
					return agent.Request{}, errors.New("outbound rotation requires a mutable, configured outbound binding")
				}
				auth, err := endpointCredential(env, "ENCLAVE_AGENT_NEXT_OUTBOUND")
				if err != nil {
					return agent.Request{}, err
				}
				auth.URL, auth.Delivery = request.Outbound[0].URL, agent.External
				request.Outbound = []agent.EndpointCredential{auth}
			}
			// The third prompt demonstrates rotation after two warm turns.
			if env.Get("ENCLAVE_AGENT_NEXT_MODEL_TOKEN") != "" {
				request.Model.Auth, err = endpointCredential(env, "ENCLAVE_AGENT_NEXT_MODEL")
				if err != nil {
					return agent.Request{}, err
				}
			}
			if env.Get("ENCLAVE_AGENT_NEXT_MCP_TOKEN") != "" && len(request.MCPServers) != 0 {
				request.MCPServers = append([]agent.MCPServer(nil), request.MCPServers...)
				request.MCPServers[0].Auth, err = endpointCredential(env, "ENCLAVE_AGENT_NEXT_MCP")
				if err != nil {
					return agent.Request{}, err
				}
			}
		}

		return request, nil
	}
}

type turnClient interface {
	Run(context.Context, agent.Request, agent.EventHandler) (agent.Result, error)
	Cancel(context.Context, agent.SessionRef) error
}

func chatLoop(ctx context.Context, client turnClient, state *savedState, next func(int, string) (agent.Request, error), file string, input io.Reader) (agent.SessionRef, error) {
	fmt.Println("Enter a message per line. /exit leaves the chat. Ctrl-D also exits.")
	scanner := bufio.NewScanner(input)
	scanner.Buffer(nil, 1<<20)
	turn := 0
	for {
		fmt.Print("You> ")
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return state.Session, err
			}
			break
		}
		prompt := strings.TrimSpace(scanner.Text())
		if prompt == "/exit" {
			break
		}
		if prompt == "" {
			continue
		}
		request, err := next(turn, prompt)
		if err != nil {
			return state.Session, err
		}
		turnCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		fmt.Print("Agent> ")
		_, err = runPrompts(turnCtx, client, state, []agent.Request{request}, file, 0)
		cancel()
		if err != nil {
			return state.Session, err
		}
		turn++
	}
	if turn == 0 {
		return agent.SessionRef{}, nil
	}
	return state.Session, nil
}

// Run all prompts on one client so a warm process is available between turns.
func runPrompts(ctx context.Context, client turnClient, state *savedState, requests []agent.Request, file string, cancelAfter time.Duration) (agent.SessionRef, error) {
	if err := state.reconcileHistory(); err != nil {
		return state.Session, err
	}
	for i, request := range requests {
		if state.Session.SessionID != "" {
			ref := state.Session
			request.Create = sandbox.CreateOptions{}
			request.Session = &ref
		}
		request.History = append([]agent.Message{}, state.History...)
		if len(requests) > 1 {
			fmt.Printf("\nTurn %d\n", i+1)
		}
		var timer *time.Timer
		result, err := client.Run(ctx, request, func(event agent.Event) error {
			if event.Type == agent.SessionReady {
				state.Session = *event.Session
				if err := saveState(file, *state); err != nil {
					return err
				}
				if cancelAfter > 0 && i == len(requests)-1 {
					saved := *event.Session
					timer = time.AfterFunc(cancelAfter, func() {
						cancelCtx, stop := context.WithTimeout(context.Background(), 7*time.Second)
						defer stop()
						_ = client.Cancel(cancelCtx, saved)
					})
				}
			}
			if tool := event.Tool; tool != nil {
				fmt.Fprintf(os.Stderr, "turn=%s tool=%q call=%q status=%s elapsed_ms=%d\n", event.TurnID, tool.Name, tool.ID, tool.Status, tool.DurationMS)
			}
			if event.Update != nil && event.Update.Update.AgentMessageChunk != nil {
				if text := event.Update.Update.AgentMessageChunk.Content.Text; text != nil {
					fmt.Print(text.Text)
				}
			}
			return nil
		})
		if timer != nil {
			timer.Stop()
		}
		if result.Session.Sandbox.ID != "" && state.Pending == nil {
			state.Session = result.Session
		}
		err = state.record(result, err)
		if state.Session.Sandbox.ID != "" {
			err = errors.Join(err, saveState(file, *state))
		}
		if err != nil {
			return state.Session, err
		}
		fmt.Printf("\nStop reason: %s\n", result.StopReason)
	}
	return state.Session, nil
}

type savedState struct {
	Pending    *pendingCreation `json:",omitempty"`
	incomplete bool             // current invocation only, including earlier chat turns

	Session     agent.SessionRef
	History     []agent.Message
	Interrupted []interruptedTurn `json:",omitempty"`
}

type interruptedTurn struct {
	TurnID     string         `json:",omitempty"`
	StopReason acp.StopReason `json:",omitempty"`
	Messages   []agent.Message
}

func (s *savedState) record(result agent.Result, err error) error {
	if err == nil && result.Complete() {
		history := append(s.History, result.Messages...)
		if err = agent.ValidateHistory(history); err == nil {
			s.History = history
			return nil
		}
	}
	s.incomplete = true
	if len(result.Messages) != 0 {
		s.Interrupted = append(s.Interrupted, interruptedTurn{TurnID: result.TurnID, StopReason: result.StopReason, Messages: result.Messages})
	}
	return err
}

// Older example versions persisted an unfinished tool group in History.
func (s *savedState) reconcileHistory() error {
	err := agent.ValidateHistory(s.History)
	if err == nil || einowire.ValidateMessages(s.History) != nil {
		return err
	}
	for i := len(s.History) - 1; i >= 0; i-- {
		// A validated transcript cannot have unresolved calls before a user message.
		if s.History[i].Role == einowire.User {
			s.Interrupted = append(s.Interrupted, interruptedTurn{Messages: append([]agent.Message(nil), s.History[i:]...)})
			s.History = s.History[:i]
			return nil
		}
	}
	return err
}

func loadState(data []byte, state *savedState) error {
	if err := json.Unmarshal(data, state); err != nil {
		return err
	}
	if state.Session.SessionID != "" || state.Session.Sandbox.ID != "" {
		return nil
	}
	return json.Unmarshal(data, &state.Session)
}

func saveState(file string, state savedState) error {
	if file == "" {
		return nil
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".enclave-session-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
