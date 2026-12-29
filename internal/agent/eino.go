package agent

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
)

// EinoSettings configures a single turn in the sandbox worker. With no local
// tools configured, the worker has only the caller's MCP tools.
type EinoSettings struct {
	Instructions string `json:"instructions,omitempty"`
	// LocalTools accepts filesystem, shell and skills.
	LocalTools []string `json:"local_tools,omitempty"`
	MaxSteps   int      `json:"max_steps,omitempty"`
	// Temperature ranges from 0 to 2. Nil uses the model default.
	Temperature *float32 `json:"temperature,omitempty"`
}

// GenericLaunch rejects Eino-only settings for plain ACP workers.
func GenericLaunch(command sandbox.Command, req Request) (Launch, error) {
	if req.Model.configured() || requiresEino(req) {
		return Launch{}, sandbox.Unsupported("configure Eino options for generic ACP")
	}
	return Launch{Start: func(context.Context, sandbox.Provider, sandbox.SandboxRef, ModelConfig, Token) (sandbox.Command, error) {
		return command, nil
	}}, nil
}

func requiresEino(req Request) bool {
	return req.History != nil || req.Settings.Instructions != "" || len(req.Settings.LocalTools) != 0 || req.Settings.MaxSteps != 0 || req.Settings.Temperature != nil
}

func einoPromptMeta(req Request) (acp.Meta, error) {
	prompt := einowire.Prompt{History: req.History, Settings: einowire.Settings(req.Settings)}
	if err := prompt.Validate(); err != nil {
		return nil, err
	}
	if prompt.History == nil {
		prompt.History = []*schema.Message{}
	}
	meta, err := acp.NewMeta(map[string]any{einowire.Key: prompt})
	if err == nil {
		maps.Copy(meta, einowire.TurnMeta(req.TurnID))
	}
	return meta, err
}

func einoMessages(meta acp.Meta, secrets []string) ([]*schema.Message, error) {
	var result einowire.Result
	if err := meta.Get(einowire.Key, &result); err != nil {
		return nil, err
	}
	if result.Messages == nil {
		return nil, fmt.Errorf("missing turn messages")
	}
	if err := einowire.ValidateMessages(result.Messages); err != nil {
		return nil, err
	}
	return sanitize(result.Messages, secrets)
}

// ValidateHistory checks a caller-owned transcript, including tool result links.
// A partial turn may be useful for inspection but invalid for continuation.
func ValidateHistory(history []*schema.Message) error { return einowire.ValidateHistory(history) }

// ValidateEino allows an empty configuration for a preconfigured worker.
func ValidateEino(m ModelConfig) error {
	if !m.configured() {
		return nil
	}
	u, err := url.Parse(m.BaseURL)
	if strings.TrimSpace(m.Name) == "" || strings.ContainsRune(m.Name, 0) || err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return sandbox.ErrInvalid
	}
	return nil
}

// EinoLaunch configures a caller-installed Eino ACP worker for an
// OpenAI-compatible model endpoint. Install the worker before launch.
func EinoLaunch(command sandbox.Command) Launch {
	validate := func(model ModelConfig) error {
		if err := sandbox.ValidateCommand(command); err != nil {
			return err
		}
		return ValidateEino(model)
	}
	return Launch{Eino: true, Validate: validate, Start: func(_ context.Context, _ sandbox.Provider, _ sandbox.SandboxRef, model ModelConfig, token Token) (sandbox.Command, error) {
		if err := validate(model); err != nil {
			return sandbox.Command{}, err
		}
		if !model.configured() {
			return command, nil
		}
		cmd := command
		cmd.Env = make(map[string]string, len(command.Env)+5)
		maps.Copy(cmd.Env, command.Env)
		cmd.Env["ENCLAVE_MODEL_URL"] = model.BaseURL
		cmd.Env["ENCLAVE_MODEL_NAME"] = model.Name
		cmd.Env["ENCLAVE_MODEL_HEADER"] = model.Auth.Header
		cmd.Env["ENCLAVE_MODEL_EXTERNAL"] = strconv.FormatBool(model.Auth.Delivery == External)
		delete(cmd.Env, "ENCLAVE_MODEL_TOKEN")
		if model.Auth.Delivery != External && token.Value != "" {
			cmd.Env["ENCLAVE_MODEL_TOKEN"] = token.Value
		}
		return cmd, nil
	}}
}
