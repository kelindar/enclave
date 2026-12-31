package demo

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadEnv(t *testing.T) {
	root := t.TempDir()
	child := filepath.Join(root, "examples", "sprites")
	require.NoError(t, os.MkdirAll(child, 0700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "go.mod"), nil, 0600))
	t.Chdir(child)

	env, err := LoadEnv()
	require.NoError(t, err)
	assert.Empty(t, env)

	const fileKey = "ENCLAVE_EXAMPLE_TEST_FILE"
	const overrideKey = "ENCLAVE_EXAMPLE_TEST_OVERRIDE"
	contents := "# Shared provider settings\n\n" + fileKey + "=org/id/secret+=#\n" + overrideKey + "=file\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, ".env"), []byte(contents), 0600))
	t.Setenv(overrideKey, "exported")
	env, err = LoadEnv()
	require.NoError(t, err)
	assert.Equal(t, "org/id/secret+=#", env.Get(fileKey))
	assert.Equal(t, "exported", env.Get(overrideKey))

	require.NoError(t, os.WriteFile(filepath.Join(root, ".env"), []byte("# comment\nprivate-input\n"), 0600))
	_, err = LoadEnv()
	require.ErrorContains(t, err, ".env line 2")
	assert.NotContains(t, err.Error(), "private-input")
}

func TestEnvErrors(t *testing.T) {
	t.Chdir(t.TempDir())
	require.Empty(t, MustLoadEnv())
	require.NoError(t, os.WriteFile("go.mod", nil, 0600))
	for _, line := range []string{"=missing", "space key=value", "no equals"} {
		require.NoError(t, os.WriteFile(".env", []byte(line), 0600))
		_, err := LoadEnv()
		require.ErrorContains(t, err, "line 1")
	}
	_, err := readEnv(".")
	require.ErrorContains(t, err, "read .env")
}

func TestEnvFilesystem(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.Symlink("go.mod", "go.mod"))
	_, err := LoadEnv()
	require.Error(t, err)
	_, err = readEnv("go.mod")
	require.Error(t, err)
	require.NoError(t, os.Remove("go.mod"))
	require.NoError(t, os.Remove(dir))
	_, err = LoadEnv()
	require.ErrorIs(t, err, os.ErrNotExist)
}
