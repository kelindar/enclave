package main

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func skillWorkspace(t *testing.T) string {
	t.Helper()
	cwd := t.TempDir()
	require.NoError(t, os.CopyFS(cwd, os.DirFS("testdata/workspace")))
	return cwd
}

func workspaceTools(t *testing.T, cwd string, enabled ...string) map[string]tool.BaseTool {
	t.Helper()
	handlers, err := localHandlers(t.Context(), cwd, enabled)
	require.NoError(t, err)
	tools := make(map[string]tool.BaseTool)
	for _, handler := range handlers {
		_, run, err := handler.BeforeAgent(t.Context(), &adk.ChatModelAgentContext{})
		require.NoError(t, err)
		for _, item := range run.Tools {
			info, err := item.Info(t.Context())
			require.NoError(t, err)
			tools[info.Name] = item
		}
	}
	return tools
}

func TestLocalExecution(t *testing.T) {
	root := filepath.Join(t.TempDir(), "worker's dir")
	require.NoError(t, os.Mkdir(root, 0755))
	tools := workspaceTools(t, root, fileTools, shellTools)
	file := filepath.Join(root, "output.txt")
	args, err := json.Marshal(map[string]string{"file_path": file, "content": "fixture-data"})
	require.NoError(t, err)
	write, ok := tools["write_file"].(tool.InvokableTool)
	require.True(t, ok)
	_, err = write.InvokableRun(t.Context(), string(args))
	require.NoError(t, err)
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "fixture-data", string(data))

	shell, ok := tools[executeTool].(tool.StreamableTool)
	require.True(t, ok)
	for name, tc := range map[string]struct{ args, want string }{
		"output":    {`{"command":"echo fixture-shell"}`, "fixture-shell\n"},
		"directory": {`{"command":"pwd"}`, root + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			reader, err := shell.StreamableRun(t.Context(), tc.args)
			require.NoError(t, err)
			defer reader.Close()
			var output strings.Builder
			for {
				chunk, err := reader.Recv()
				if errors.Is(err, io.EOF) {
					break
				}
				require.NoError(t, err)
				output.WriteString(chunk)
			}
			assert.Equal(t, tc.want, output.String())
		})
	}
}

func TestLocalTools(t *testing.T) {
	root := skillWorkspace(t)
	for enabled, want := range map[string][]string{
		fileTools:  {"edit_file", "glob", "grep", "ls", "read_file", "write_file"},
		shellTools: {executeTool},
		skillTools: {"skill"},
	} {
		t.Run(enabled, func(t *testing.T) {
			got := workspaceTools(t, root, enabled)
			assert.Equal(t, want, slices.Sorted(maps.Keys(got)))
			if enabled == skillTools {
				require.Contains(t, got, "skill")
				info, err := got["skill"].Info(t.Context())
				require.NoError(t, err)
				assert.Contains(t, info.Desc, "report")
			}
		})
	}
}
