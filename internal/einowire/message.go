package einowire

import (
	"encoding/json"
	"errors"
)

// Role identifies the author of a transcript message.
type Role string

const (
	System    Role = "system"
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)

// Message is one transcript entry. Keep the original value when replaying
// history so provider metadata travels with the typed fields.
type Message struct {
	Role       Role
	Content    string
	ToolCallID string
	ToolCalls  []ToolCall
	Parts      []Part
	extra      fields
}

// ToolCall describes a function invocation. Arguments holds the JSON argument string.
type ToolCall struct {
	ID              string
	Type            string
	Name            string
	Arguments       string
	extra, function fields
}

// Part is a text, media, reasoning or tool search content block.
type Part struct {
	Type                      string
	Text                      string
	Image, Audio, Video, File *Media
	legacy                    bool
	extra                     fields
}

// Media describes an attachment by location or inline base64 data.
type Media struct {
	URL        *string
	URI        string
	Base64Data *string
	MIMEType   string
	extra      fields
}

// Retain unrecognized fields verbatim, including numbers too large for float64.
// Only write to a fresh map so copies of a message can be edited independently.
type fields map[string]json.RawMessage

func (f *fields) decode(data []byte, targets map[string]any) error {
	if err := json.Unmarshal(data, f); err != nil {
		return err
	}
	return f.extract(targets)
}

func (f *fields) extract(targets map[string]any) error {
	for key, dst := range targets {
		raw, ok := (*f)[key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return err
		}
		delete(*f, key)
	}
	if len(*f) == 0 {
		*f = nil
	}
	return nil
}

func (f fields) encode(values map[string]any) ([]byte, error) {
	for k, v := range f {
		values[k] = v
	}
	return json.Marshal(values)
}

func (p Part) kind(role Role) string {
	switch {
	case p.legacy || role == System:
		return "multi_content"
	case role == Assistant:
		return "assistant_output_multi_content"
	default:
		return "user_input_multi_content"
	}
}

func (m Message) MarshalJSON() ([]byte, error) {
	v := map[string]any{"role": m.Role, "content": m.Content}
	if m.ToolCallID != "" {
		v["tool_call_id"] = m.ToolCallID
	}
	if len(m.ToolCalls) > 0 {
		v["tool_calls"] = m.ToolCalls
	}
	if len(m.Parts) > 0 {
		groups := map[string][]Part{}
		for _, part := range m.Parts {
			key := part.kind(m.Role)
			part.legacy = key == "multi_content"
			groups[key] = append(groups[key], part)
		}
		for key, parts := range groups {
			v[key] = parts
		}
	}
	return m.extra.encode(v)
}

func (m *Message) UnmarshalJSON(data []byte) error {
	var x Message
	var legacy, input, output []Part
	if err := x.extra.decode(data, map[string]any{
		"role": &x.Role, "content": &x.Content, "tool_call_id": &x.ToolCallID, "tool_calls": &x.ToolCalls,
		"multi_content": &legacy, "user_input_multi_content": &input, "assistant_output_multi_content": &output,
	}); err != nil {
		return err
	}
	if len(input) > 0 && x.Role != User || len(output) > 0 && x.Role != Assistant {
		return errors.New("unsupported content for transcript role")
	}
	// Older transcripts can include legacy blocks alongside role-specific ones.
	for i := range legacy {
		if !legacy[i].legacy && (legacy[i].Image != nil || legacy[i].Video != nil || legacy[i].Audio != nil || legacy[i].File != nil) {
			return errors.New("invalid legacy content part")
		}
		legacy[i].legacy = true
	}
	x.Parts = input
	if len(output) > 0 {
		x.Parts = output
	}
	for _, part := range x.Parts {
		if part.legacy {
			return errors.New("unexpected legacy media")
		}
	}
	if len(legacy) > 0 {
		x.Parts = append(legacy, x.Parts...)
	}
	*m = x
	return nil
}

func (c ToolCall) MarshalJSON() ([]byte, error) {
	fn := map[string]any{"name": c.Name, "arguments": c.Arguments}
	for key, value := range c.function {
		fn[key] = value
	}
	return c.extra.encode(map[string]any{"id": c.ID, "type": c.Type, "function": fn})
}

func (c *ToolCall) UnmarshalJSON(data []byte) error {
	var x ToolCall
	if err := x.extra.decode(data, map[string]any{"id": &x.ID, "type": &x.Type, "function": &x.function}); err != nil {
		return err
	}
	if err := x.function.extract(map[string]any{"name": &x.Name, "arguments": &x.Arguments}); err != nil {
		return err
	}
	*c = x
	return nil
}

func (p Part) MarshalJSON() ([]byte, error) {
	v := map[string]any{"type": p.Type}
	if p.Text != "" {
		v["text"] = p.Text
	}
	for key, src := range map[string]*Media{"image": p.Image, "audio": p.Audio, "video": p.Video, "file": p.File} {
		if src != nil {
			if p.legacy {
				key += "_url"
			}
			v[key] = src
		}
	}
	return p.extra.encode(v)
}

func (p *Part) UnmarshalJSON(data []byte) error {
	var x Part
	if err := x.extra.decode(data, map[string]any{"type": &x.Type, "text": &x.Text}); err != nil {
		return err
	}
	media := map[string]any{"image": &x.Image, "audio": &x.Audio, "video": &x.Video, "file": &x.File}
	for key := range media {
		if _, ok := x.extra[key+"_url"]; ok {
			x.legacy = true
			break
		}
	}
	if x.legacy {
		media = map[string]any{"image_url": &x.Image, "audio_url": &x.Audio, "video_url": &x.Video, "file_url": &x.File}
	}
	if err := x.extra.extract(media); err != nil {
		return err
	}
	*p = x
	return nil
}

func (s Media) MarshalJSON() ([]byte, error) {
	v := map[string]any{}
	if s.URL != nil {
		v["url"] = s.URL
	}
	if s.URI != "" {
		v["uri"] = s.URI
	}
	if s.Base64Data != nil {
		v["base64data"] = s.Base64Data
	}
	if s.MIMEType != "" {
		v["mime_type"] = s.MIMEType
	}
	return s.extra.encode(v)
}

func (s *Media) UnmarshalJSON(data []byte) error {
	var x Media
	if err := x.extra.decode(data, map[string]any{
		"url": &x.URL, "uri": &x.URI, "base64data": &x.Base64Data, "mime_type": &x.MIMEType,
	}); err != nil {
		return err
	}
	*s = x
	return nil
}
