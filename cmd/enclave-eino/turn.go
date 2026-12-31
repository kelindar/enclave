package main

import (
	"context"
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
	s := w.lookup(req.SessionId)
	if s == nil {
		return acp.PromptResponse{}, fmt.Errorf("unknown session %q", req.SessionId)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	meta, err := decodePrompt(req.Meta)
	if err != nil {
		return acp.PromptResponse{}, acp.NewInvalidParams(nil)
	}
	ctx, err = turnContext(ctx, req.Meta)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	user, err := s.userMessage(ctx, req.Prompt)
	if err != nil {
		if ctx.Err() != nil {
			return turnResult(acp.StopReasonCancelled, nil, nil)
		}
		return acp.PromptResponse{}, err
	}
	if user == nil {
		return acp.PromptResponse{}, errors.New("prompt contains no supported content")
	}
	agent, err := w.agent(ctx, req.SessionId, s, meta.Settings)
	if err != nil {
		return acp.PromptResponse{}, err
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: true})
	meta.History = append(meta.History, user)
	collector := turnCollector{local: meta.Settings.LocalTools, messages: []*schema.Message{user}, startedTools: make(map[string]bool)}
	err = collector.collect(ctx, w, req.SessionId, runner.Run(ctx, meta.History))
	return collector.result(ctx, err)
}

func (w *worker) agent(ctx context.Context, id acp.SessionId, s *session, settings einowire.Settings) (*adk.ChatModelAgent, error) {
	chatModel, err := newModel(ctx, settings.Temperature)
	if err != nil {
		return nil, err
	}
	handlers, err := localHandlers(ctx, s.workDir, settings.LocalTools)
	if err != nil {
		return nil, err
	}
	tools := compose.ToolsNodeConfig{Tools: s.tools, ExecuteSequentially: true}
	if len(settings.LocalTools) > 0 {
		tools.ToolCallMiddlewares = []compose.ToolMiddleware{observeTools(settings.LocalTools, func(ctx context.Context, n acp.SessionNotification) error {
			n.SessionId = id
			return w.peer.SessionUpdate(ctx, n)
		})}
	}
	return adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{
		Name:          workerName,
		Instruction:   settings.Instructions,
		Model:         chatModel,
		ToolsConfig:   adk.ToolsConfig{ToolsNodeConfig: tools},
		MaxIterations: settings.MaxSteps,
		Handlers:      handlers,
	})
}

func (c *turnCollector) collect(ctx context.Context, w *worker, id acp.SessionId, iter *adk.AsyncIterator[*adk.AgentEvent]) error {
	for ev, ok := iter.Next(); ok; ev, ok = iter.Next() {
		if ev == nil {
			continue
		}
		if ev.Err != nil {
			return ev.Err
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		message, err := w.readMessage(ctx, id, ev.Output.MessageOutput)
		if err != nil {
			return err
		}
		if message == nil {
			continue
		}
		if err := c.add(ctx, w, id, message); err != nil {
			return err
		}
	}
	return nil
}
