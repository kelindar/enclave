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
		for _, c := range m.ToolCalls {
			v.ToolCalls = append(v.ToolCalls, einowire.ToolCall{ID: c.ID, Name: c.Function.Name})
		}
	}
	return p, check.Validate()
}

func media(src schema.MessagePartCommon) *einowire.Media {
	return &einowire.Media{URL: src.URL, Base64Data: src.Base64Data}
}

func (m *historyMessage) loadParts() bool {
	role := einowire.Role(m.Role)
	switch {
	case len(m.Input) > 0 && role != einowire.User,
		len(m.Output) > 0 && role != einowire.Assistant,
		len(m.Legacy) > 0 && role == einowire.Tool:
		return false
	}
	if m.Input != nil {
		m.UserInputMultiContent = make([]schema.MessageInputPart, len(m.Input))
	}
	for i, v := range m.Input {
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
	if m.Output != nil {
		m.AssistantGenMultiContent = make([]schema.MessageOutputPart, len(m.Output))
	}
	for i, v := range m.Output {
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
	if m.Legacy != nil {
		m.MultiContent = make([]schema.ChatMessagePart, len(m.Legacy))
	}
	for i, v := range m.Legacy {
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

	// The model retains a pointer to the embedded Message. Drop the temporary slices.
	m.Input, m.Output, m.Legacy = nil, nil, nil
	return true
}
