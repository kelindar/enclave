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
	History  []json.RawMessage `json:"history"`
	Settings Settings          `json:"settings"`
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

func ValidateMessages(messages []json.RawMessage) error {
	return validateMessages(messages, false)
}

// ValidateHistory requires every assistant tool call in the caller's
// transcript to have a corresponding tool result. A returned turn delta may
// end with an interrupted assistant call, so ValidateMessages leaves that
// final group open for the caller to handle.
func ValidateHistory(messages []json.RawMessage) error {
	return validateMessages(messages, true)
}

// Decode only the fields required for validation. Forward the original JSON
// so provider-specific fields and large numbers survive a round trip.
type message struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
	Legacy []part `json:"multi_content"`
	Input  []part `json:"user_input_multi_content"`
	Output []part `json:"assistant_output_multi_content"`
}

func validateMessages(messages []json.RawMessage, complete bool) error {
	calls := make(map[string]bool) // true until the corresponding result arrives
	pending := 0
	for _, raw := range messages {
		var m message
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		if pending != 0 && m.Role != "tool" {
			return errors.New("unresolved tool calls must be followed by tool results")
		}
		if m.Role != "tool" && m.ToolCallID != "" {
			return errors.New("unexpected tool result ID")
		}
		if m.Role != "assistant" && len(m.ToolCalls) > 0 {
			return errors.New("only assistant messages can call tools")
		}
		if m.Role != "user" && len(m.Input) > 0 || m.Role != "assistant" && len(m.Output) > 0 {
			return errors.New("unsupported content for transcript role")
		}
		switch m.Role {
		case "user", "system":
		case "assistant":
			for _, call := range m.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return errors.New("tool call requires an ID and function name")
				}
				if _, seen := calls[call.ID]; seen {
					return fmt.Errorf("duplicate tool call %q", call.ID)
				}
				calls[call.ID] = true
				pending++
			}
		case "tool":
			if len(m.Legacy) > 0 {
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
		for _, p := range m.Legacy {
			if !p.valid("legacy") {
				return errors.New("invalid legacy content part")
			}
		}
		for _, p := range m.Input {
			if !p.valid("input") {
				return errors.New("invalid input content part")
			}
		}
		for _, p := range m.Output {
			if !p.valid("output") {
				return errors.New("invalid output content part")
			}
		}
	}
	if complete && pending != 0 {
		return errors.New("history contains an unresolved tool call")
	}
	return nil
}

type source struct {
	URL  *string `json:"url"`
	URI  string  `json:"uri"`
	Data *string `json:"base64data"`
}

type part struct {
	Type                      string `json:"type"`
	Text                      string `json:"text"`
	Image, Audio, Video, File *source
	ImageURL                  *source   `json:"image_url"`
	AudioURL                  *source   `json:"audio_url"`
	VideoURL                  *source   `json:"video_url"`
	FileURL                   *source   `json:"file_url"`
	Reasoning                 *struct{} `json:"reasoning"`
	Search                    *struct{} `json:"tool_search_result"`
}

func (p part) valid(kind string) bool {
	media := [4]*source{p.Image, p.Audio, p.Video, p.File}
	if kind == "legacy" {
		media = [4]*source{p.ImageURL, p.AudioURL, p.VideoURL, p.FileURL}
	}
	types := [...]string{"image_url", "audio_url", "video_url", "file_url"}
	for i, src := range media {
		if (src != nil) != (p.Type == types[i]) {
			return false
		}
		if src == nil {
			continue
		}
		url := src.URL != nil && *src.URL != ""
		if kind == "legacy" {
			if url == (src.URI != "") {
				return false
			}
		} else if src.Data != nil {
			if *src.Data == "" || src.URL != nil {
				return false
			}
		} else if !url {
			return false
		}
	}
	if p.Reasoning != nil || p.Search != nil {
		return p.Text == "" && (kind == "output" && p.Type == "reasoning" && p.Reasoning != nil && p.Search == nil ||
			kind == "input" && p.Type == "tool_search_result" && p.Search != nil && p.Reasoning == nil)
	}
	switch p.Type {
	case "text", "image_url", "audio_url", "video_url":
		return true
	case "file_url":
		return kind != "output"
	default:
		return false
	}
}
