// Package einowire defines the metadata shared by the SDK and Eino worker.
package einowire

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
)

const Key = "enclave.dev/eino"
const WorkerKey = "enclave.dev/worker"
const TurnKey = "enclave.dev/turn-id"
const TurnHeader = "X-Enclave-Turn-ID"
const ToolKey = "enclave.dev/tool"
const Major = 1

type ToolEvent struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Origin     string `json:"origin"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

type Capabilities struct {
	Major      int  `json:"major"`
	TurnID     bool `json:"turn_id"`
	ToolEvents bool `json:"tool_events"`
}

func ValidTurnID(id string) bool {
	if len(id) > 128 {
		return false
	}
	for _, c := range id {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func TurnMeta(id string) acp.Meta {
	if id == "" {
		return nil
	}
	raw, _ := json.Marshal(id)
	return acp.Meta{TurnKey: raw}
}

type Settings struct {
	Instructions string   `json:"instructions,omitempty"`
	LocalTools   []string `json:"local_tools,omitempty"`
	MaxSteps     int      `json:"max_steps,omitempty"`
	Temperature  *float32 `json:"temperature,omitempty"`
}

type Prompt struct {
	History  []Message `json:"history"`
	Settings Settings  `json:"settings"`
}

type Result[T any] struct {
	Messages []T `json:"messages"`
}

func (p Prompt) Validate() error {
	if p.Settings.MaxSteps < 0 || p.Settings.Temperature != nil && (*p.Settings.Temperature < 0 || *p.Settings.Temperature > 2) {
		return errors.New("invalid model settings")
	}
	for _, name := range p.Settings.LocalTools {
		switch name {
		case "filesystem", "shell", "skills":
		default:
			return errors.New("invalid local tool")
		}
	}
	return ValidateHistory(p.History)
}

func DecodePrompt(meta acp.Meta) (Prompt, error) {
	if _, ok := meta[Key]; !ok {
		return Prompt{}, errors.New("Eino metadata is required")
	}
	var p Prompt
	if err := meta.Get(Key, &p); err != nil {
		return Prompt{}, err
	}
	if p.History == nil {
		return Prompt{}, errors.New("history is required")
	}
	return p, p.Validate()
}

// ValidateMessages permits an interrupted final group of tool calls.
func ValidateMessages(messages []Message) error {
	return validateMessages(messages, false)
}

// ValidateHistory requires every assistant tool call in the caller's
// transcript to have a corresponding tool result. A returned turn delta may
// end with an interrupted assistant call, so ValidateMessages leaves that
// final group open for the caller to handle.
func ValidateHistory(messages []Message) error {
	return validateMessages(messages, true)
}

func validateMessages(messages []Message, complete bool) error {
	calls := toolCalls{open: make(map[string]bool)}
	for _, m := range messages {
		if err := m.validateRole(calls.pending > 0); err != nil {
			return err
		}
		if err := calls.accept(m); err != nil {
			return err
		}
		for _, p := range m.Parts {
			if !p.valid(m.Role) {
				return errors.New("invalid transcript content part")
			}
		}
	}
	if complete && calls.pending != 0 {
		return errors.New("history contains an unresolved tool call")
	}
	return nil
}

type toolCalls struct {
	open    map[string]bool // Keep closed IDs to reject duplicate calls.
	pending int
}

func (calls *toolCalls) accept(m Message) error {
	if m.Role == Tool {
		if !calls.open[m.ToolCallID] {
			return fmt.Errorf("tool result %q has no corresponding tool call", m.ToolCallID)
		}
		calls.open[m.ToolCallID] = false
		calls.pending--
		return nil
	}
	for _, call := range m.ToolCalls {
		if call.ID == "" || call.Name == "" {
			return errors.New("tool call requires an ID and function name")
		}
		if _, seen := calls.open[call.ID]; seen {
			return fmt.Errorf("duplicate tool call %q", call.ID)
		}
		calls.open[call.ID] = true
		calls.pending++
	}
	return nil
}

func (m Message) validateRole(pending bool) error {
	switch {
	case pending && m.Role != Tool:
		return errors.New("unresolved tool calls must be followed by tool results")
	case m.Role != Tool && m.ToolCallID != "":
		return errors.New("unexpected tool result ID")
	case m.Role != Assistant && len(m.ToolCalls) > 0:
		return errors.New("only assistant messages can call tools")
	case m.Role == Tool && len(m.Parts) > 0:
		return errors.New("tool message contains unsupported fields")
	}
	switch m.Role {
	case User, System, Assistant, Tool:
		return nil
	default:
		return errors.New("invalid transcript role")
	}
}

func (p Part) valid(role Role) bool {
	reason, search := p.extra["reasoning"], p.extra["tool_search_result"]
	for _, raw := range [...]json.RawMessage{reason, search} {
		if raw != nil && !bytes.HasPrefix(raw, []byte("{")) {
			return false
		}
	}
	return PartCheck{Part: p, Legacy: p.legacy, Reasoning: reason != nil, Search: search != nil}.Valid(role)
}

// PartCheck carries only the fields needed to validate a native content block.
type PartCheck struct {
	Part
	Legacy, Reasoning, Search bool
}

// Valid checks the role and payload against the declared content type.
func (p PartCheck) Valid(role Role) bool {
	legacy := p.Legacy || role == System
	media := [...]*Media{p.Image, p.Audio, p.Video, p.File}
	types := [...]string{"image_url", "audio_url", "video_url", "file_url"}
	for i, src := range media {
		if (src != nil) != (p.Type == types[i]) || src != nil && !src.valid(legacy) {
			return false
		}
	}
	if p.Reasoning || p.Search {
		return p.validExtension(role, legacy)
	}
	switch p.Type {
	case "text", "image_url", "audio_url", "video_url":
		return true
	case "file_url":
		return legacy || role != Assistant
	default:
		return false
	}
}

func (p PartCheck) validExtension(role Role, legacy bool) bool {
	switch {
	case legacy || p.Text != "" || p.Reasoning == p.Search:
		return false
	case p.Reasoning:
		return role == Assistant && p.Type == "reasoning"
	default:
		return role == User && p.Type == "tool_search_result"
	}
}

func (m Media) valid(legacy bool) bool {
	url := m.URL != nil && *m.URL != ""
	switch {
	case legacy:
		return url != (m.URI != "")
	case m.Base64Data != nil:
		return *m.Base64Data != "" && m.URL == nil
	default:
		return url
	}
}
