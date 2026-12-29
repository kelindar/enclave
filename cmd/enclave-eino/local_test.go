package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/stretchr/testify/require"
)

func TestLocalExecution(t *testing.T) {
	root := t.TempDir()
	handlers, err := localHandlers(t.Context(), root, []string{"filesystem", "shell"})
	require.NoError(t, err)
	_, run, err := handlers[0].BeforeAgent(t.Context(), &adk.ChatModelAgentContext{})
	require.NoError(t, err)
	tools := make(map[string]tool.BaseTool)
	for _, item := range run.Tools {
		info, err := item.Info(t.Context())
		require.NoError(t, err)
		tools[info.Name] = item
	}
	file := filepath.Join(root, "output.txt")
	args, err := json.Marshal(map[string]string{"file_path": file, "content": "fixture-data"})
	require.NoError(t, err)
	_, err = tools["write_file"].(tool.InvokableTool).InvokableRun(t.Context(), string(args))
	require.NoError(t, err)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, "fixture-data", string(data))
	reader, err := tools["execute"].(tool.StreamableTool).StreamableRun(t.Context(), `{"command":"printf fixture-shell"}`)
	require.NoError(t, err)
	defer reader.Close()
	var output strings.Builder
	for {
		chunk, err := reader.Recv()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		output.WriteString(chunk)
	}
	require.Contains(t, output.String(), "fixture-shell")
	reader, err = tools["execute"].(tool.StreamableTool).StreamableRun(t.Context(), `{"command":"pwd"}`)
	require.NoError(t, err)
	defer reader.Close()
	chunk, err := reader.Recv()
	require.NoError(t, err)
	require.Equal(t, root+"\n", chunk)
}

func TestLocalHandlersTools(t *testing.T) {
	for _, scenario := range []struct {
		name              string
		enabled, expected []string
	}{
		{"filesystem", []string{"filesystem"}, []string{"edit_file", "glob", "grep", "ls", "read_file", "write_file"}},
		{"shell", []string{"shell"}, []string{"execute"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			handlers, err := localHandlers(t.Context(), t.TempDir(), scenario.enabled)
			require.NoError(t, err)
			require.Len(t, handlers, 1)
			_, runContext, err := handlers[0].BeforeAgent(t.Context(), &adk.ChatModelAgentContext{})
			require.NoError(t, err)
			names := make([]string, 0, len(runContext.Tools))
			for _, item := range runContext.Tools {
				info, err := item.Info(t.Context())
				require.NoError(t, err)
				names = append(names, info.Name)
			}
			sort.Strings(names)
			require.Equal(t, scenario.expected, names)
		})
	}
}

func TestLocalHandlersSkills(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "skills", "report")
	require.NoError(t, os.MkdirAll(skillDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: report\ndescription: make reports\n---\nUse the report format."), 0644))

	handlers, err := localHandlers(context.Background(), root, []string{"skills"})
	require.NoError(t, err)
	require.Len(t, handlers, 1)
	_, runContext, err := handlers[0].BeforeAgent(context.Background(), &adk.ChatModelAgentContext{})
	require.NoError(t, err)
	require.Len(t, runContext.Tools, 1)
	info, err := runContext.Tools[0].Info(context.Background())
	require.NoError(t, err)
	require.Equal(t, "skill", info.Name)
	require.Contains(t, info.Desc, "report")
}
