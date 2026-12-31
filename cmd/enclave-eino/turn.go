package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

func (w *worker) Prompt(ctx context.Context, req acp.PromptRequest) (_ acp.PromptResponse, err error) {
	defer func() { err = protocolError(err) }()
	w.mu.Lock()
	s := w.sessions[string(req.SessionId)]
	w.mu.Unlock()
	if s == nil {
		return acp.PromptResponse{}, fmt.Errorf("unknown session %q", req.SessionId)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, err := einowire.DecodePrompt(req.Meta)
	if err != nil {
		return acp.PromptResponse{}, acp.NewInvalidParams(nil)
	}
	messages := make([]*schema.Message, len(meta.History), len(meta.History)+1)
	for i, raw := range meta.History {
		if err := json.Unmarshal(raw, &messages[i]); err != nil {
			return acp.PromptResponse{}, acp.NewInvalidParams(nil)
		}
	}
	ctx, err = turnContext(ctx, req.Meta)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	text, parts, err := promptParts(ctx, req.Prompt, s.mcp)
	if err != nil {
		if ctx.Err() != nil {
			return turnResult(acp.StopReasonCancelled, nil, nil)
		}
		return acp.PromptResponse{}, err
	}
	if text == "" && len(parts) == 0 {
		return acp.PromptResponse{}, errors.New("prompt contains no supported content")
	}
	user := schema.UserMessage(text)
	if len(parts) != 0 {
		user.Content = ""
		user.UserInputMultiContent = parts
	}
	messages = append(messages, user)
	chatModel, err := newModel(ctx, meta.Settings.Temperature)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	handlers, err := localHandlers(ctx, s.workDir, meta.Settings.LocalTools)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	tools := compose.ToolsNodeConfig{Tools: flattenTools(s.mcp), ExecuteSequentially: true}
	if len(meta.Settings.LocalTools) > 0 {
		tools.ToolCallMiddlewares = []compose.ToolMiddleware{observeTools(meta.Settings.LocalTools, func(ctx context.Context, n acp.SessionNotification) error {
			n.SessionId = req.SessionId
			return w.peer.Load().SessionUpdate(ctx, n)
		})}
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          "enclave-eino",
		Instruction:   meta.Settings.Instructions,
		Model:         chatModel,
		ToolsConfig:   adk.ToolsConfig{ToolsNodeConfig: tools},
		MaxIterations: meta.Settings.MaxSteps,
		Handlers:      handlers,
	})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: true})
	iter := runner.Run(ctx, messages)
	collector := turnCollector{local: meta.Settings.LocalTools, messages: []*schema.Message{user}, startedTools: make(map[string]bool)}
	for {
		ev, ok := iter.Next()
		if !ok {
			break
		}
		if ev == nil {
			continue
		}
		if ev.Err != nil {
			return collector.result(ctx, ev.Err)
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		message, err := w.readMessage(ctx, req.SessionId, ev.Output.MessageOutput)
		if err != nil {
			return collector.result(ctx, err)
		}
		if message != nil {
			if err := collector.add(ctx, w, req.SessionId, message); err != nil {
				return collector.result(ctx, err)
			}
		}
	}
	return collector.result(ctx, nil)
}
