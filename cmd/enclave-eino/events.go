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
		if output.Role == schema.Assistant || chunk.Role == schema.Assistant {
			if err := w.emitText(ctx, id, chunk); err != nil {
				return nil, err
			}
		}
	}
	if len(chunks) == 0 {
		return nil, nil
	}
	return schema.ConcatMessages(chunks)
}

func (w *worker) emitText(ctx context.Context, id acp.SessionId, message *schema.Message) error {
	peer := w.peer.Load()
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
	if message.Role == schema.Assistant {
		c.finish = ""
		if message.ResponseMeta != nil {
			c.finish = message.ResponseMeta.FinishReason
		}
	}
	if meta := message.ResponseMeta; meta != nil {
		if value := meta.Usage; value != nil {
			if c.usage == nil {
				c.usage = &acp.Usage{}
			}
			c.usage.InputTokens += int64(value.PromptTokens)
			c.usage.OutputTokens += int64(value.CompletionTokens)
			c.usage.TotalTokens += int64(value.TotalTokens)
		}
	}
	peer := w.peer.Load()
	switch message.Role {
	case schema.Assistant:
		c.messages = append(c.messages, message)
		if peer == nil {
			return nil
		}
		for _, call := range message.ToolCalls {
			if call.ID == "" || c.startedTools[call.ID] {
				continue
			}
			if localOrigin(c.local, call.Function.Name) != "" {
				continue
			}
			c.startedTools[call.ID] = true
			if err := peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: acp.StartToolCall(acp.ToolCallId(call.ID), call.Function.Name, acp.WithStartName(call.Function.Name), acp.WithStartStatus(acp.ToolCallStatusInProgress), acp.WithStartRawInput(json.RawMessage(call.Function.Arguments)))}); err != nil {
				return err
			}
		}
	case schema.Tool:
		c.messages = append(c.messages, message)
		if peer != nil && c.startedTools[message.ToolCallID] {
			return peer.SessionUpdate(ctx, acp.SessionNotification{SessionId: id, Update: acp.UpdateToolCall(acp.ToolCallId(message.ToolCallID), acp.WithUpdateStatus(acp.ToolCallStatusCompleted), acp.WithUpdateRawOutput(message.Content))})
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
