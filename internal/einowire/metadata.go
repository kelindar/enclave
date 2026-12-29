// Package einowire defines the metadata shared by the SDK and Eino worker.
package einowire

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"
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
	History  []*schema.Message `json:"history"`
	Settings Settings          `json:"settings"`
}

type Result struct {
	Messages []*schema.Message `json:"messages"`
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
	var wire struct {
		History  json.RawMessage `json:"history"`
		Settings Settings        `json:"settings"`
	}
	if err := meta.Get(Key, &wire); err != nil {
		return Prompt{}, err
	}
	history := strings.TrimSpace(string(wire.History))
	if history == "" || history == "null" || history[0] != '[' {
		return Prompt{}, errors.New("history is required")
	}
	p := Prompt{Settings: wire.Settings}
	if err := json.Unmarshal(wire.History, &p.History); err != nil {
		return Prompt{}, err
	}
	return p, p.Validate()
}

func ValidateMessages(messages []*schema.Message) error {
	return validateMessages(messages, false)
}

// ValidateHistory requires every assistant tool call in the caller's
// transcript to have a corresponding tool result. A returned turn delta may
// end with an interrupted assistant call, so ValidateMessages leaves that
// final group open for the caller to handle.
func ValidateHistory(messages []*schema.Message) error {
	return validateMessages(messages, true)
}

func validateMessages(messages []*schema.Message, complete bool) error {
	calls := make(map[string]struct{})
	seen := make(map[string]struct{})
	for _, message := range messages {
		if message == nil {
			return errors.New("nil transcript message")
		}
		if len(calls) != 0 && message.Role != schema.Tool {
			return errors.New("unresolved tool calls must be followed by tool results")
		}
		if err := validateLegacyParts(message.MultiContent); err != nil {
			return err
		}
		switch message.Role {
		case schema.User:
			if message.ToolCallID != "" || len(message.ToolCalls) != 0 || len(message.AssistantGenMultiContent) != 0 {
				return errors.New("user message contains tool metadata")
			}
			if err := validateInputParts(message); err != nil {
				return err
			}
		case schema.System:
			if message.ToolCallID != "" || len(message.ToolCalls) != 0 || len(message.UserInputMultiContent) != 0 || len(message.AssistantGenMultiContent) != 0 {
				return errors.New("system message contains unsupported fields")
			}
		case schema.Assistant:
			if message.ToolCallID != "" || len(message.UserInputMultiContent) != 0 {
				return errors.New("assistant message contains unsupported fields")
			}
			if err := validateOutputParts(message); err != nil {
				return err
			}
			for _, call := range message.ToolCalls {
				if call.ID == "" || call.Function.Name == "" {
					return errors.New("tool call requires an ID and function name")
				}
				if _, exists := seen[call.ID]; exists {
					return fmt.Errorf("duplicate tool call %q", call.ID)
				}
				calls[call.ID] = struct{}{}
				seen[call.ID] = struct{}{}
			}
		case schema.Tool:
			if message.ToolCallID == "" {
				return errors.New("tool message requires a tool call ID")
			}
			if _, exists := calls[message.ToolCallID]; !exists {
				return fmt.Errorf("tool result %q has no corresponding tool call", message.ToolCallID)
			}
			delete(calls, message.ToolCallID)
			if len(message.ToolCalls) != 0 || len(message.MultiContent) != 0 || len(message.UserInputMultiContent) != 0 || len(message.AssistantGenMultiContent) != 0 {
				return errors.New("tool message contains unsupported fields")
			}
		default:
			return errors.New("invalid transcript role")
		}
	}
	if complete && len(calls) != 0 {
		return errors.New("history contains an unresolved tool call")
	}
	return nil
}

func validateInputParts(message *schema.Message) error {
	for _, part := range message.UserInputMultiContent {
		switch part.Type {
		case schema.ChatMessagePartTypeText:
			if part.Image != nil || part.Audio != nil || part.Video != nil || part.File != nil || part.ToolSearchResult != nil {
				return errors.New("invalid text input part")
			}
		case schema.ChatMessagePartTypeImageURL:
			if part.Image == nil || !validSource(part.Image.MessagePartCommon) || part.Audio != nil || part.Video != nil || part.File != nil || part.ToolSearchResult != nil {
				return errors.New("invalid image input part")
			}
		case schema.ChatMessagePartTypeAudioURL:
			if part.Audio == nil || !validSource(part.Audio.MessagePartCommon) || part.Image != nil || part.Video != nil || part.File != nil || part.ToolSearchResult != nil {
				return errors.New("invalid audio input part")
			}
		case schema.ChatMessagePartTypeVideoURL:
			if part.Video == nil || !validSource(part.Video.MessagePartCommon) || part.Image != nil || part.Audio != nil || part.File != nil || part.ToolSearchResult != nil {
				return errors.New("invalid video input part")
			}
		case schema.ChatMessagePartTypeFileURL:
			if part.File == nil || !validSource(part.File.MessagePartCommon) || part.Image != nil || part.Audio != nil || part.Video != nil || part.ToolSearchResult != nil {
				return errors.New("invalid file input part")
			}
		case schema.ChatMessagePartTypeToolSearchResult:
			if part.ToolSearchResult == nil || part.Image != nil || part.Audio != nil || part.Video != nil || part.File != nil || part.Text != "" {
				return errors.New("invalid tool search input part")
			}
		default:
			return errors.New("unsupported input content part")
		}
	}
	return nil
}

func validateOutputParts(message *schema.Message) error {
	for _, part := range message.AssistantGenMultiContent {
		switch part.Type {
		case schema.ChatMessagePartTypeText:
			if part.Image != nil || part.Audio != nil || part.Video != nil || part.Reasoning != nil {
				return errors.New("invalid text output part")
			}
		case schema.ChatMessagePartTypeImageURL:
			if part.Image == nil || !validSource(part.Image.MessagePartCommon) || part.Audio != nil || part.Video != nil || part.Reasoning != nil {
				return errors.New("invalid image output part")
			}
		case schema.ChatMessagePartTypeAudioURL:
			if part.Audio == nil || !validSource(part.Audio.MessagePartCommon) || part.Image != nil || part.Video != nil || part.Reasoning != nil {
				return errors.New("invalid audio output part")
			}
		case schema.ChatMessagePartTypeVideoURL:
			if part.Video == nil || !validSource(part.Video.MessagePartCommon) || part.Image != nil || part.Audio != nil || part.Reasoning != nil {
				return errors.New("invalid video output part")
			}
		case schema.ChatMessagePartTypeReasoning:
			if part.Reasoning == nil || part.Image != nil || part.Audio != nil || part.Video != nil || part.Text != "" {
				return errors.New("invalid reasoning output part")
			}
		default:
			return errors.New("unsupported output content part")
		}
	}
	return nil
}

func validSource(value schema.MessagePartCommon) bool {
	return value.URL != nil && *value.URL != "" && value.Base64Data == nil || value.Base64Data != nil && *value.Base64Data != "" && value.URL == nil
}

func validateLegacyParts(parts []schema.ChatMessagePart) error {
	for _, part := range parts {
		switch part.Type {
		case schema.ChatMessagePartTypeText:
			if part.ImageURL != nil || part.AudioURL != nil || part.VideoURL != nil || part.FileURL != nil {
				return errors.New("invalid legacy text part")
			}
		case schema.ChatMessagePartTypeImageURL:
			if part.ImageURL == nil || !validLegacySource(part.ImageURL.URL, part.ImageURL.URI) || part.AudioURL != nil || part.VideoURL != nil || part.FileURL != nil {
				return errors.New("invalid legacy image part")
			}
		case schema.ChatMessagePartTypeAudioURL:
			if part.AudioURL == nil || !validLegacySource(part.AudioURL.URL, part.AudioURL.URI) || part.ImageURL != nil || part.VideoURL != nil || part.FileURL != nil {
				return errors.New("invalid legacy audio part")
			}
		case schema.ChatMessagePartTypeVideoURL:
			if part.VideoURL == nil || !validLegacySource(part.VideoURL.URL, part.VideoURL.URI) || part.ImageURL != nil || part.AudioURL != nil || part.FileURL != nil {
				return errors.New("invalid legacy video part")
			}
		case schema.ChatMessagePartTypeFileURL:
			if part.FileURL == nil || !validLegacySource(part.FileURL.URL, part.FileURL.URI) || part.ImageURL != nil || part.AudioURL != nil || part.VideoURL != nil {
				return errors.New("invalid legacy file part")
			}
		default:
			return errors.New("unsupported legacy content part")
		}
	}
	return nil
}

func validLegacySource(url, uri string) bool {
	return (url == "") != (uri == "")
}
