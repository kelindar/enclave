package main

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	localbackend "github.com/cloudwego/eino-ext/adk/backend/local"
	"github.com/cloudwego/eino/adk"
	adkfs "github.com/cloudwego/eino/adk/filesystem"
	"github.com/cloudwego/eino/adk/middlewares/filesystem"
	"github.com/cloudwego/eino/adk/middlewares/skill"
	"github.com/cloudwego/eino/schema"
)

// localHandlers creates only the local tools explicitly enabled for a turn.
// The provider sandbox is the security boundary. Eino's local backend has no
// root option, so filesystem tools retain sandbox-wide access. Shell commands
// start in cwd and skills are read from cwd/skills.
func localHandlers(ctx context.Context, cwd string, enabled []string) ([]adk.ChatModelAgentMiddleware, error) {
	if len(enabled) == 0 {
		return nil, nil
	}
	var filesystemEnabled, shellEnabled, skillsEnabled bool
	for _, name := range enabled {
		switch name {
		case "filesystem":
			filesystemEnabled = true
		case "shell":
			shellEnabled = true
		case "skills":
			skillsEnabled = true
		}
	}

	backend, err := localbackend.NewBackend(ctx, &localbackend.Config{})
	if err != nil {
		return nil, fmt.Errorf("create local filesystem backend: %w", err)
	}

	handlers := make([]adk.ChatModelAgentMiddleware, 0, 2)
	if filesystemEnabled || shellEnabled {
		config := &filesystem.MiddlewareConfig{Backend: backend}
		if !filesystemEnabled {
			disabled := &filesystem.ToolConfig{Disable: true}
			config.LsToolConfig = disabled
			config.ReadFileToolConfig = disabled
			config.WriteFileToolConfig = disabled
			config.EditFileToolConfig = disabled
			config.GlobToolConfig = disabled
			config.GrepToolConfig = disabled
		}
		if shellEnabled {
			config.StreamingShell = workspaceShell{backend: backend, cwd: cwd}
		}
		handler, err := filesystem.New(ctx, config)
		if err != nil {
			return nil, fmt.Errorf("create local tools: %w", err)
		}
		handlers = append(handlers, handler)
	}
	if skillsEnabled {
		skillBackend, err := skill.NewBackendFromFilesystem(ctx, &skill.BackendFromFilesystemConfig{
			Backend: backend,
			BaseDir: filepath.Join(cwd, "skills"),
		})
		if err != nil {
			return nil, fmt.Errorf("create skills backend: %w", err)
		}
		handler, err := skill.NewMiddleware(ctx, &skill.Config{Backend: skillBackend})
		if err != nil {
			return nil, fmt.Errorf("create skills middleware: %w", err)
		}
		handlers = append(handlers, handler)
	}
	return handlers, nil
}

type workspaceShell struct {
	backend *localbackend.Local
	cwd     string
}

func (s workspaceShell) ExecuteStreaming(ctx context.Context, input *adkfs.ExecuteRequest) (*schema.StreamReader[*adkfs.ExecuteResponse], error) {
	command := *input
	command.Command = "cd -- " + shellQuote(s.cwd) + " && (" + input.Command + ")"
	return s.backend.ExecuteStreaming(ctx, &command)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}
