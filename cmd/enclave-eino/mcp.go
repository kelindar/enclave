package main

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"strings"

	officialmcp "github.com/cloudwego/eino-ext/components/tool/mcp/officialmcp"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	acp "github.com/coder/acp-go-sdk"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpConnection struct {
	name    string
	session *mcp.ClientSession
	tools   []tool.BaseTool
}

func promptParts(ctx context.Context, content []acp.ContentBlock, connections []*mcpConnection) (string, []schema.MessageInputPart, error) {
	var builder strings.Builder
	var parts []schema.MessageInputPart
	var multimodal bool
	addText := func(text string) {
		if text != "" {
			builder.WriteString(text)
			parts = append(parts, schema.MessageInputPart{Type: schema.ChatMessagePartTypeText, Text: text})
		}
	}
	for _, block := range content {
		if block.Text != nil {
			addText(block.Text.Text)
			continue
		}
		if block.Image != nil {
			multimodal = true
			parts = append(parts, resourcePart(block.Image.MimeType, block.Image.Data))
			continue
		}
		if block.ResourceLink == nil {
			return "", nil, errors.New("unsupported prompt content block")
		}
		resource, err := readResource(ctx, connections, block.ResourceLink.Uri, block.ResourceLink.Meta)
		if err != nil {
			return "", nil, err
		}
		for _, item := range resource.Contents {
			if item == nil {
				continue
			}
			addText(item.Text)
			if len(item.Blob) != 0 {
				if strings.HasPrefix(item.MIMEType, "text/") {
					addText(string(item.Blob))
				} else {
					multimodal = true
					parts = append(parts, resourcePart(item.MIMEType, base64.StdEncoding.EncodeToString(item.Blob)))
				}
			}
		}
	}
	if !multimodal {
		parts = nil
	}
	return builder.String(), parts, nil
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

func readResource(ctx context.Context, connections []*mcpConnection, uri string, meta acp.Meta) (*mcp.ReadResourceResult, error) {
	const key = "enclave.dev/mcp-server"
	var name string
	if _, specified := meta[key]; specified {
		if err := meta.Get(key, &name); err != nil || name == "" {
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

func flattenTools(connections []*mcpConnection) []tool.BaseTool {
	var result []tool.BaseTool
	for _, connection := range connections {
		result = append(result, connection.tools...)
	}
	return result
}

func (w *worker) connectMCP(ctx context.Context, servers []acp.McpServer) (_ []*mcpConnection, err error) {
	connections := make([]*mcpConnection, 0, len(servers))
	names := make(map[string]bool, len(servers))
	defer func() {
		if err != nil {
			for _, conn := range connections {
				_ = conn.session.Close()
			}
		}
	}()
	for _, server := range servers {
		name, transport, err := mcpTransport(server)
		if err != nil {
			return nil, err
		}
		if name == "" || names[name] {
			return nil, errors.New("unique MCP server names are required")
		}
		names[name] = true
		client := mcp.NewClient(&mcp.Implementation{Name: "enclave-eino", Version: "0.1.0"}, nil)
		connected, err := client.Connect(ctx, transport, nil)
		if err != nil {
			return nil, err
		}
		tools, err := officialmcp.GetTools(ctx, &officialmcp.Config{Cli: connected, ServerName: name})
		if err != nil {
			_ = connected.Close()
			return nil, err
		}
		connections = append(connections, &mcpConnection{name: name, session: connected, tools: tools})
	}
	return connections, nil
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
