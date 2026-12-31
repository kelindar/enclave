package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	sandbox "github.com/kelindar/enclave/internal/driver"
	"github.com/kelindar/enclave/internal/einowire"
)

type peer struct {
	turnID     string
	mu         sync.Mutex
	sessionID  string
	emit       EventHandler
	permission PermissionHandler
	cancel     context.CancelFunc
	turnCtx    context.Context
	secrets    []string
	pending    []acp.SessionNotification
	output     []acp.ContentBlock
	err        error
}

func (p *peer) start(sessionID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sessionID = sessionID
}

func (p *peer) finish() ([]acp.ContentBlock, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		_ = p.flushPending()
	}
	p.sessionID = ""
	return p.output, p.err
}

func (p *peer) publish(event Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.event(event)
}

func (p *peer) fail(err error) error {
	if p.err == nil {
		p.err = err
		p.cancel()
	}
	return p.err
}

func (p *peer) event(event Event) error {
	if p.emit == nil || p.err != nil {
		return p.err
	}
	event.TurnID = p.turnID
	if err := p.emit(event); err != nil {
		return p.fail(err)
	}
	return nil
}

// sanitize projects agent data into a fresh ACP value. Never decode into the
// original protocol value, which may share slices or maps with the copy.
func sanitize[T any](value T, secrets []string) (T, error) {
	var projected T
	data, err := encodeVisible(value, secrets)
	if err != nil {
		return projected, err
	}
	err = json.Unmarshal(data, &projected)
	return projected, err
}

func encodeVisible(value any, secrets []string) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil || len(secrets) == 0 {
		return data, err
	}
	return redactJSON(data, secrets)
}

func redactJSON(data []byte, secrets []string) ([]byte, error) {
	var decoded any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	return json.Marshal(redactValues(decoded, secrets))
}

func redactString(value string, secrets []string) string {
	for _, secret := range secrets {
		value = strings.ReplaceAll(value, secret, "[redacted]")
	}
	return value
}

func redactValues(value any, secrets []string) any {
	switch data := value.(type) {
	case string:
		return redactString(data, secrets)
	case map[string]any:
		for key, item := range data {
			if redactString(key, secrets) != key {
				delete(data, key)
			} else {
				data[key] = redactValues(item, secrets)
			}
		}
	case []any:
		for i, item := range data {
			data[i] = redactValues(item, secrets)
		}
	}
	return value
}

func updateText(update *acp.SessionNotification) *acp.ContentBlockText {
	switch u := update.Update; {
	case u.AgentMessageChunk != nil:
		return u.AgentMessageChunk.Content.Text
	case u.AgentThoughtChunk != nil:
		return u.AgentThoughtChunk.Content.Text
	}
	return nil
}

func (p *peer) emitUpdate(update acp.SessionNotification) error {
	if message := update.Update.AgentMessageChunk; message != nil {
		content := message.Content
		if p.emit != nil {
			var err error
			content, err = sanitize(content, nil)
			if err != nil {
				return p.fail(failure("copy agent output", sandbox.ErrState, sandbox.Unknown, err))
			}
		}
		p.output = append(p.output, content)
	}
	event := Event{Type: SessionUpdate, Update: &update}
	if _, ok := update.Meta[einowire.ToolKey]; ok {
		var tool ToolEvent
		if err := update.Meta.Get(einowire.ToolKey, &tool); err != nil {
			return p.fail(err)
		}
		event.Tool = &tool
	}
	return p.event(event)
}

func (p *peer) flushPending() error {
	pending := p.pending
	p.pending = nil
	for _, update := range pending {
		if err := p.emitUpdate(update); err != nil {
			return err
		}
	}
	return nil
}

func tokenPrefixLength(text string, secrets []string) int {
	length := 0
	for _, secret := range secrets {
		for n := min(len(secret)-1, len(text)); n > length; n-- {
			if strings.HasSuffix(text, secret[:n]) {
				length = n
				break
			}
		}
	}
	return length
}

func joinedText(chunks []*acp.ContentBlockText) string {
	var joined strings.Builder
	for _, chunk := range chunks {
		joined.WriteString(chunk.Text)
	}
	return joined.String()
}

// Replace matches from right to left so earlier text offsets remain valid.
// Put the replacement in the chunk where the match begins, keeping intervening
// events and legitimate text in their original order.
func redactChunks(chunks []*acp.ContentBlockText, secrets []string) bool {
	for _, secret := range secrets {
		text := joinedText(chunks)
		for end := len(text); end >= len(secret); {
			start := strings.LastIndex(text[:end], secret)
			if start < 0 {
				break
			}
			redactRange(chunks, start, start+len(secret))
			end = start
		}
	}
	return tokenPrefixLength(joinedText(chunks), secrets) != 0
}

func redactRange(chunks []*acp.ContentBlockText, start, end int) {
	for _, chunk := range chunks {
		size := len(chunk.Text)
		if start < size {
			marker := ""
			if start >= 0 {
				marker = "[redacted]"
			}
			chunk.Text = chunk.Text[:max(0, start)] + marker + chunk.Text[min(size, end):]
		}
		if end <= size {
			return
		}
		start -= size
		end -= size
	}
}

// Hold back a suffix that could be the start of a credential in the next chunk.
func (p *peer) holdPrefix(update *acp.SessionNotification) {
	text := updateText(update)
	if text == nil {
		return
	}
	length := tokenPrefixLength(text.Text, p.secrets)
	if length == 0 {
		return
	}
	cut := len(text.Text) - length
	tail := text.Text[cut:]
	text.Text = text.Text[:cut]
	pending := acp.SessionNotification{SessionId: update.SessionId, Update: acp.UpdateAgentMessageText(tail)}
	if update.Update.AgentThoughtChunk != nil {
		pending.Update = acp.UpdateAgentThoughtText(tail)
	}
	p.pending = append(p.pending, pending)
}

func (p *peer) projectText(update acp.SessionNotification) error {
	if len(p.pending) == 0 {
		p.holdPrefix(&update)
		return p.emitUpdate(update)
	}
	p.pending = append(p.pending, update)
	var messages, thoughts []*acp.ContentBlockText
	for i := range p.pending {
		if text := updateText(&p.pending[i]); text != nil {
			if p.pending[i].Update.AgentMessageChunk != nil {
				messages = append(messages, text)
			} else {
				thoughts = append(thoughts, text)
			}
		}
	}
	messagePrefix := redactChunks(messages, p.secrets)
	thoughtPrefix := redactChunks(thoughts, p.secrets)
	// ponytail: bounded lookahead preserves ordered events; permission requests
	// flush immediately and a long unresolved sequence cannot stall streaming.
	if (messagePrefix || thoughtPrefix) && len(p.pending) < 32 {
		return nil
	}
	return p.flushPending()
}

func (p *peer) SessionUpdate(_ context.Context, update acp.SessionNotification) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessionID == "" || string(update.SessionId) != p.sessionID || p.err != nil {
		return p.err
	}
	visible := update
	if len(p.secrets) > 0 {
		var err error
		visible, err = sanitize(update, p.secrets)
		if err != nil {
			return p.fail(failure("sanitize agent update", sandbox.ErrState, sandbox.Unknown, err))
		}
	}
	return p.projectText(visible)
}

func cancelledPermission() acp.RequestPermissionResponse {
	return acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Cancelled: &acp.RequestPermissionOutcomeCancelled{}}}
}

// Publish the request under the peer lock, then release it before calling
// the permission handler. A cancellation can arrive while the decision is pending.
func (p *peer) beginPermission(req acp.RequestPermissionRequest) (acp.RequestPermissionRequest, acp.RequestPermissionResponse, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	denied := cancelledPermission()
	if p.sessionID == "" || string(req.SessionId) != p.sessionID {
		return acp.RequestPermissionRequest{}, denied, false
	}
	for _, option := range req.Options {
		if option.Kind == acp.PermissionOptionKindRejectOnce {
			denied = acp.RequestPermissionResponse{Outcome: acp.RequestPermissionOutcome{Selected: &acp.RequestPermissionOutcomeSelected{OptionId: option.OptionId}}}
			break
		}
	}
	visible, err := sanitize(req, p.secrets)
	if err != nil {
		p.fail(failure("sanitize permission request", sandbox.ErrState, sandbox.Unknown, err))
		return acp.RequestPermissionRequest{}, denied, false
	}
	// Permission IDs belong to the protocol. A redacted ID cannot safely be
	// accepted as a choice, so cancel rather than exposing an ambiguous option.
	if len(visible.Options) != len(req.Options) {
		p.fail(failure("sanitize permission options", sandbox.ErrState, sandbox.Unknown, nil))
		return acp.RequestPermissionRequest{}, denied, false
	}
	for i, option := range visible.Options {
		if option.OptionId != req.Options[i].OptionId {
			p.fail(failure("sanitize permission option", sandbox.ErrState, sandbox.Unknown, nil))
			return acp.RequestPermissionRequest{}, cancelledPermission(), false
		}
	}
	if p.flushPending() != nil {
		return acp.RequestPermissionRequest{}, denied, false
	}
	return visible, denied, p.emitPermission(visible) == nil
}

// The observer and the decision handler must not share mutable request fields.
func (p *peer) emitPermission(req acp.RequestPermissionRequest) error {
	if p.emit != nil && p.permission != nil {
		var err error
		req, err = sanitize(req, nil)
		if err != nil {
			return p.fail(failure("copy permission request", sandbox.ErrState, sandbox.Unknown, err))
		}
	}
	return p.event(Event{Type: PermissionRequested, Permission: &req})
}

func (p *peer) RequestPermission(ctx context.Context, req acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	visible, denied, ok := p.beginPermission(req)
	if !ok {
		return denied, nil
	}
	response := p.decidePermission(ctx, visible, req.Options, denied)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sessionID != string(req.SessionId) || p.err != nil {
		return denied, nil
	}
	// Acceptance precedes PermissionResolved. Later cancellation stops the turn.
	if ctx.Err() != nil || p.turnCtx.Err() != nil {
		response = denied
	}
	visibleResponse, err := sanitize(response, p.secrets)
	if err != nil {
		p.fail(failure("sanitize permission decision", sandbox.ErrState, sandbox.Unknown, err))
		return denied, nil
	}
	if p.event(Event{Type: PermissionResolved, Decision: &visibleResponse}) != nil {
		return denied, nil
	}
	return response, nil
}

func (p *peer) decidePermission(ctx context.Context, visible acp.RequestPermissionRequest, options []acp.PermissionOption, denied acp.RequestPermissionResponse) acp.RequestPermissionResponse {
	if p.permission == nil || ctx.Err() != nil || p.turnCtx.Err() != nil {
		return denied
	}
	decisionCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopTurn := context.AfterFunc(p.turnCtx, cancel)
	defer stopTurn()

	decision, err := p.permission(decisionCtx, visible)
	switch {
	case err != nil || decisionCtx.Err() != nil || decision.Outcome.Validate() != nil:
		return denied
	case decision.Outcome.Cancelled != nil:
		return decision
	}
	// Validate requires exactly one outcome and cancellation was handled above.
	for _, option := range options {
		if decision.Outcome.Selected.OptionId == option.OptionId {
			return decision
		}
	}
	return denied
}
