// Command enclave-eino serves Eino agents over ACP on standard input and output.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

func (w *worker) readMessage(ctx context.Context, id acp.SessionId, output *adk.MessageVariant) (*schema.Message, error) {
	if !output.IsStreaming {
		message := output.Message
		if message != nil && message.Role == schema.Assistant {
			return message, w.emitText(ctx, id, message)
		}
		return message, nil
	}
	return w.readStream(ctx, id, output)
}

func (w *worker) readStream(ctx context.Context, id acp.SessionId, output *adk.MessageVariant) (*schema.Message, error) {
	stream := output.MessageStream
	defer stream.Close()
	var chunks []*schema.Message
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if chunk == nil {
			continue
		}
		chunks = append(chunks, chunk)
		if output.Role != schema.Assistant && chunk.Role != schema.Assistant {
			continue
		}
		if err := w.emitText(ctx, id, chunk); err != nil {
			return nil, err
		}
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	return schema.ConcatMessages(chunks)
}

func (w *worker) emitText(ctx context.Context, id acp.SessionId, message *schema.Message) error {
	peer := w.peer
	if peer == nil {
		return nil
	}
	if message.ReasoningContent != "" {
		if err := peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: acp.UpdateAgentThoughtText(message.ReasoningContent)}); err != nil {
			return err
		}
	}
	if message.Content != "" {
		return peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: acp.UpdateAgentMessageText(message.Content)})
	}
	return nil
}

func turnResult(reason acp.StopReason, messages []*schema.Message, usage *acp.Usage) (acp.PromptResponse, error) {
	if messages == nil {
		messages = []*schema.Message{}
	}
	meta, err := acp.NewMeta(map[string]any{einowire.Key: einowire.Result[*schema.Message]{Messages: messages}})
	if err != nil {
		return acp.PromptResponse{}, err
	}
	return acp.PromptResponse{StopReason: reason, Meta: meta, Usage: usage}, nil
}

// turnCollector owns the transcript delta and terminal state of one prompt.
type turnCollector struct {
	local        []string
	messages     []*schema.Message
	usage        *acp.Usage
	startedTools map[string]bool
	finish       string
}

func (c *turnCollector) add(ctx context.Context, w *worker, id acp.SessionId, message *schema.Message) error {
	meta := message.ResponseMeta
	if meta != nil && meta.Usage != nil {
		if c.usage == nil {
			c.usage = &acp.Usage{}
		}
		c.usage.InputTokens += int64(meta.Usage.PromptTokens)
		c.usage.OutputTokens += int64(meta.Usage.CompletionTokens)
		c.usage.TotalTokens += int64(meta.Usage.TotalTokens)
	}

	switch message.Role {
	case schema.User, schema.System:
		return nil
	case schema.Assistant:
		c.finish = ""
		if meta != nil {
			c.finish = meta.FinishReason
		}
		c.messages = append(c.messages, message)
		if w.peer != nil {
			return c.startTools(ctx, w.peer, id, message.ToolCalls)
		}
	case schema.Tool:
		c.messages = append(c.messages, message)
		if w.peer != nil && c.startedTools[message.ToolCallID] {
			update := acp.UpdateToolCall(acp.ToolCallId(message.ToolCallID),
				acp.WithUpdateStatus(acp.ToolCallStatusCompleted), acp.WithUpdateRawOutput(message.Content))
			return w.peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: update})
		}
	}
	return nil
}

func (c *turnCollector) startTools(ctx context.Context, peer *acp.AgentSideConnection, id acp.SessionId, calls []schema.ToolCall) error {
	for _, call := range calls {
		if call.ID == "" || c.startedTools[call.ID] || localOrigin(c.local, call.Function.Name) != "" {
			continue
		}
		c.startedTools[call.ID] = true
		update := acp.StartToolCall(acp.ToolCallId(call.ID), call.Function.Name,
			acp.WithStartName(call.Function.Name), acp.WithStartStatus(acp.ToolCallStatusInProgress),
			acp.WithStartRawInput(json.RawMessage(call.Function.Arguments)))
		if err := peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: update}); err != nil {
			return err
		}
	}
	return nil
}

func (c *turnCollector) result(ctx context.Context, err error) (acp.PromptResponse, error) {
	var reason acp.StopReason
	switch {
	case ctx.Err() != nil:
		reason = acp.StopReasonCancelled
	case errors.Is(err, adk.ErrExceedMaxIterations):
		reason = acp.StopReasonMaxTurnRequests
	case err != nil:
		return acp.PromptResponse{}, err
	default:
		switch strings.ToLower(c.finish) {
		case "stop":
			reason = acp.StopReasonEndTurn
		case "length", "max_tokens":
			reason = acp.StopReasonMaxTokens
		case "content_filter", "refusal":
			reason = acp.StopReasonRefusal
		case "tool_calls", "function_call":
			reason = acp.StopReasonMaxTurnRequests
		case "cancelled", "canceled":
			reason = acp.StopReasonCancelled
		default:
			return acp.PromptResponse{}, errors.New("model finished without a recognized terminal reason")
		}
	}
	return turnResult(reason, c.messages, c.usage)
}
