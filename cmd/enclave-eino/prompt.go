package main

import (
	"errors"

	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/kelindar/enclave/internal/einowire"
)

type prompt struct {
	History  []*schema.Message `json:"history"`
	Settings einowire.Settings `json:"settings"`
}

// Eino ignores fields belonging to another part format. Reject them during
// decoding so malformed content cannot pass validation as plain text.
type misplaced struct{}

func (*misplaced) UnmarshalJSON([]byte) error { return errors.New("misplaced content field") }

type legacyFields struct {
	ImageURL misplaced `json:"image_url"`
	AudioURL misplaced `json:"audio_url"`
	VideoURL misplaced `json:"video_url"`
	FileURL  misplaced `json:"file_url"`
}

type historyMessage struct {
	schema.Message
	Input []struct {
		schema.MessageInputPart
		legacyFields
		Reasoning misplaced `json:"reasoning"`
	} `json:"user_input_multi_content"`
	Output []struct {
		schema.MessageOutputPart
		legacyFields
		File   *misplaced `json:"file"`
		Search misplaced  `json:"tool_search_result"`
	} `json:"assistant_output_multi_content"`
	Legacy []struct {
		schema.ChatMessagePart
		Image, Audio, Video, File *misplaced
		Reasoning                 misplaced `json:"reasoning"`
		Search                    misplaced `json:"tool_search_result"`
	} `json:"multi_content"`
}

// Keep the original model messages. Only project fields used by the shared
// validator, so provider metadata and large attachments need no second decode.
func decodePrompt(meta acp.Meta) (prompt, error) {
	var raw struct {
		History  []*historyMessage `json:"history"`
		Settings einowire.Settings `json:"settings"`
	}
	if err := meta.Get(einowire.Key, &raw); err != nil {
		return prompt{}, err
	}
	if raw.History == nil {
		return prompt{}, errors.New("history is required")
	}
	p := prompt{Settings: raw.Settings, History: make([]*schema.Message, len(raw.History), len(raw.History)+1)}
	check := einowire.Prompt{Settings: p.Settings, History: make([]einowire.Message, len(p.History))}
	for i, m := range raw.History {
		if m == nil || !m.loadParts() {
			return prompt{}, errors.New("invalid transcript message")
		}
		p.History[i] = &m.Message
		v := &check.History[i]
		v.Role = einowire.Role(m.Role)
		v.ToolCallID = m.ToolCallID
		if len(m.ToolCalls) != 0 {
			v.ToolCalls = make([]einowire.ToolCall, len(m.ToolCalls))
			for j, c := range m.ToolCalls {
				v.ToolCalls[j] = einowire.ToolCall{ID: c.ID, Name: c.Function.Name}
			}
		}
	}
	return p, check.Validate()
}

func media(src schema.MessagePartCommon) *einowire.Media {
	return &einowire.Media{URL: src.URL, Base64Data: src.Base64Data}
}

func (m *historyMessage) loadParts() bool {
	role := einowire.Role(m.Role)
	if !m.loadInput(role) || !m.loadOutput(role) || !m.loadLegacy(role) {
		return false
	}

	// The model retains a pointer to the embedded Message. Drop the temporary slices.
	m.Input, m.Output, m.Legacy = nil, nil, nil
	return true
}

// Keep empty content arrays distinct from omitted ones when replaying history.
func initParts[T, U any](dst *[]T, src []U) {
	if src != nil {
		*dst = make([]T, len(src))
	}
}

func (m *historyMessage) loadInput(role einowire.Role) bool {
	if len(m.Input) > 0 && role != einowire.User {
		return false
	}
	initParts(&m.UserInputMultiContent, m.Input)
	for i := range m.Input {
		v := &m.Input[i]
		p := einowire.Part{Type: string(v.Type), Text: v.Text}
		if v.Image != nil {
			p.Image = media(v.Image.MessagePartCommon)
		}
		if v.Audio != nil {
			p.Audio = media(v.Audio.MessagePartCommon)
		}
		if v.Video != nil {
			p.Video = media(v.Video.MessagePartCommon)
		}
		if v.File != nil {
			p.File = media(v.File.MessagePartCommon)
		}
		check := einowire.PartCheck{Part: p, Search: v.ToolSearchResult != nil}
		if !check.Valid(role) {
			return false
		}
		m.UserInputMultiContent[i] = v.MessageInputPart
	}
	return true
}

func (m *historyMessage) loadOutput(role einowire.Role) bool {
	if len(m.Output) > 0 && role != einowire.Assistant {
		return false
	}
	initParts(&m.AssistantGenMultiContent, m.Output)
	for i := range m.Output {
		v := &m.Output[i]
		p := einowire.Part{Type: string(v.Type), Text: v.Text}
		if v.Image != nil {
			p.Image = media(v.Image.MessagePartCommon)
		}
		if v.Audio != nil {
			p.Audio = media(v.Audio.MessagePartCommon)
		}
		if v.Video != nil {
			p.Video = media(v.Video.MessagePartCommon)
		}
		check := einowire.PartCheck{Part: p, Reasoning: v.Reasoning != nil}
		if !check.Valid(role) {
			return false
		}
		m.AssistantGenMultiContent[i] = v.MessageOutputPart
	}
	return true
}

func (m *historyMessage) loadLegacy(role einowire.Role) bool {
	if len(m.Legacy) > 0 && role == einowire.Tool {
		return false
	}
	initParts(&m.MultiContent, m.Legacy)
	for i := range m.Legacy {
		v := &m.Legacy[i]
		p := einowire.Part{Type: string(v.Type), Text: v.Text}
		if x := v.ImageURL; x != nil {
			p.Image = &einowire.Media{URL: &x.URL, URI: x.URI}
		}
		if x := v.AudioURL; x != nil {
			p.Audio = &einowire.Media{URL: &x.URL, URI: x.URI}
		}
		if x := v.VideoURL; x != nil {
			p.Video = &einowire.Media{URL: &x.URL, URI: x.URI}
		}
		if x := v.FileURL; x != nil {
			p.File = &einowire.Media{URL: &x.URL, URI: x.URI}
		}
		check := einowire.PartCheck{Part: p, Legacy: true}
		if !check.Valid(role) {
			return false
		}
		m.MultiContent[i] = v.ChatMessagePart
	}
	return true
}
