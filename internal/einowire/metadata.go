// Package einowire defines the metadata shared by the SDK and Eino worker.
package einowire

import (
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
	calls := make(map[string]bool) // true until the corresponding result arrives
	pending := 0
	for _, m := range messages {
		if pending != 0 && m.Role != "tool" {
			return errors.New("unresolved tool calls must be followed by tool results")
		}
		if m.Role != "tool" && m.ToolCallID != "" {
			return errors.New("unexpected tool result ID")
		}
		if m.Role != "assistant" && len(m.ToolCalls) > 0 {
			return errors.New("only assistant messages can call tools")
		}
		switch m.Role {
		case "user", "system":
		case "assistant":
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Name == "" {
					return errors.New("tool call requires an ID and function name")
				}
				if _, seen := calls[call.ID]; seen {
					return fmt.Errorf("duplicate tool call %q", call.ID)
				}
				calls[call.ID] = true
				pending++
			}
		case "tool":
			if len(m.Parts) > 0 {
				return errors.New("tool message contains unsupported fields")
			}
			if !calls[m.ToolCallID] {
				return fmt.Errorf("tool result %q has no corresponding tool call", m.ToolCallID)
			}
			calls[m.ToolCallID] = false
			pending--
		default:
			return errors.New("invalid transcript role")
		}
		for _, p := range m.Parts {
			if !p.valid(m.Role) {
				return errors.New("invalid transcript content part")
			}
		}
	}
	if complete && pending != 0 {
		return errors.New("history contains an unresolved tool call")
	}
	return nil
}

func (p Part) valid(role Role) bool {
	reason, search := p.extra["reasoning"], p.extra["tool_search_result"]
	if reason != nil && (len(reason) == 0 || reason[0] != '{') || search != nil && (len(search) == 0 || search[0] != '{') {
		return false
	}
	return PartCheck{Part: p, Legacy: p.legacy, Reasoning: reason != nil, Search: search != nil}.Valid(role)
}

// PartCheck carries only the fields needed to validate a native content block.
type PartCheck struct {
	Part
	Legacy, Reasoning, Search bool
}

func (p PartCheck) Valid(role Role) bool {
	legacy := p.Legacy || role == System
	media := [4]*Media{p.Image, p.Audio, p.Video, p.File}
	types := [...]string{"image_url", "audio_url", "video_url", "file_url"}
	for i, src := range media {
		if (src != nil) != (p.Type == types[i]) {
			return false
		}
		if src == nil {
			continue
		}
		url := src.URL != nil && *src.URL != ""
		if legacy {
			if url == (src.URI != "") {
				return false
			}
		} else if src.Base64Data != nil {
			if *src.Base64Data == "" || src.URL != nil {
				return false
			}
		} else if !url {
			return false
		}
	}
	if p.Reasoning || p.Search {
		return !legacy && p.Text == "" && (role == Assistant && p.Type == "reasoning" && p.Reasoning && !p.Search ||
			role == User && p.Type == "tool_search_result" && p.Search && !p.Reasoning)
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
