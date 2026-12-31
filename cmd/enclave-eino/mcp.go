package main

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"strings"

	officialmcp "github.com/cloudwego/eino-ext/components/tool/mcp/officialmcp"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpConnection struct {
	name    string
	session *mcp.ClientSession
}

type promptParts []schema.MessageInputPart

func (p *promptParts) text(value string) {
	if value != "" {
		*p = append(*p, schema.MessageInputPart{Type: schema.ChatMessagePartTypeText, Text: value})
	}
}

func (p *promptParts) resource(items []*mcp.ResourceContents) {
	for _, item := range items {
		if item == nil {
			continue
		}
		p.text(item.Text)
		switch {
		case len(item.Blob) == 0:
			continue
		case strings.HasPrefix(item.MIMEType, "text/"):
			p.text(string(item.Blob))
		default:
			*p = append(*p, resourcePart(item.MIMEType, base64.StdEncoding.EncodeToString(item.Blob)))
		}
	}
}

func (s *session) userMessage(ctx context.Context, content []acp.ContentBlock) (*schema.Message, error) {
	var parts promptParts
	for _, block := range content {
		switch {
		case block.Text != nil:
			parts.text(block.Text.Text)
		case block.Image != nil:
			parts = append(parts, resourcePart(block.Image.MimeType, block.Image.Data))
		case block.ResourceLink != nil:
			link := block.ResourceLink
			resource, err := readResource(ctx, s.mcp, link.Uri, link.Meta)
			if err != nil {
				return nil, err
			}
			parts.resource(resource.Contents)
		default:
			return nil, errors.New("unsupported prompt content block")
		}
	}
	if len(parts) == 0 {
		return nil, nil
	}
	var text strings.Builder
	for _, part := range parts {
		if part.Type != schema.ChatMessagePartTypeText {
			return &schema.Message{Role: schema.User, UserInputMultiContent: parts}, nil
		}
		text.WriteString(part.Text)
	}
	return schema.UserMessage(text.String()), nil
}

func resourcePart(mimeType, encoded string) schema.MessageInputPart {
	common := schema.MessagePartCommon{Base64Data: &encoded, MIMEType: mimeType}
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		return schema.MessageInputPart{Type: schema.ChatMessagePartTypeImageURL, Image: &schema.MessageInputImage{MessagePartCommon: common}}
	case strings.HasPrefix(mimeType, "audio/"):
		return schema.MessageInputPart{Type: schema.ChatMessagePartTypeAudioURL, Audio: &schema.MessageInputAudio{MessagePartCommon: common}}
	case strings.HasPrefix(mimeType, "video/"):
		return schema.MessageInputPart{Type: schema.ChatMessagePartTypeVideoURL, Video: &schema.MessageInputVideo{MessagePartCommon: common}}
	default:
		return schema.MessageInputPart{Type: schema.ChatMessagePartTypeFileURL, File: &schema.MessageInputFile{MessagePartCommon: common}}
	}
}

const mcpServerKey = "enclave.dev/mcp-server"

func readResource(ctx context.Context, connections []mcpConnection, uri string, meta acp.Meta) (*mcp.ReadResourceResult, error) {
	var name string
	if _, specified := meta[mcpServerKey]; specified {
		if err := meta.Get(mcpServerKey, &name); err != nil || name == "" {
			return nil, acp.NewInvalidParams(nil)
		}
	} else if len(connections) == 1 {
		name = connections[0].name
	} else {
		return nil, errors.New("resource link requires an explicit MCP server")
	}
	for _, connection := range connections {
		if connection.name == name {
			return connection.session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
		}
	}
	return nil, errors.New("resource link references an unknown MCP server")
}

func newSession(ctx context.Context, cwd string, servers []acp.McpServer) (_ *session, err error) {
	s := &session{workDir: cwd}
	if len(servers) == 0 {
		return s, nil
	}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	s.mcp = make([]mcpConnection, 0, len(servers))
	names := make(map[string]bool, len(servers))
	for _, server := range servers {
		name, transport, err := mcpTransport(server)
		if err != nil {
			return nil, err
		}
		if name == "" || names[name] {
			return nil, errors.New("unique MCP server names are required")
		}
		names[name] = true
		client := mcp.NewClient(&mcp.Implementation{Name: workerName, Version: "0.1.0"}, nil)
		connected, err := client.Connect(ctx, transport, nil)
		if err != nil {
			return nil, err
		}
		s.mcp = append(s.mcp, mcpConnection{name: name, session: connected})
		tools, err := officialmcp.GetTools(ctx, &officialmcp.Config{Cli: connected, ServerName: name})
		if err != nil {
			return nil, err
		}
		s.tools = append(s.tools, tools...)
	}
	return s, nil
}

func mcpTransport(server acp.McpServer) (string, mcp.Transport, error) {
	switch {
	case server.Http != nil:
		client, err := endpointClient(server.Http.Url, server.Http.Headers)
		if err != nil {
			return "", nil, err
		}
		return server.Http.Name, &mcp.StreamableClientTransport{Endpoint: server.Http.Url, HTTPClient: client, MaxRetries: -1}, nil
	case server.Sse != nil:
		client, err := endpointClient(server.Sse.Url, server.Sse.Headers)
		if err != nil {
			return "", nil, err
		}
		return server.Sse.Name, &mcp.SSEClientTransport{Endpoint: server.Sse.Url, HTTPClient: client}, nil
	case server.Stdio != nil:
		env := os.Environ()
		for _, item := range server.Stdio.Env {
			env = append(env, item.Name+"="+item.Value)
		}
		command := exec.Command(server.Stdio.Command, server.Stdio.Args...)
		command.Env = env
		return server.Stdio.Name, &mcp.CommandTransport{Command: command}, nil
	default:
		return "", nil, errors.New("MCP server transport is not supported")
	}
}
