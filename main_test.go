package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRename(t *testing.T) {
	t.Run("go.mod names the new path", func(t *testing.T) {
		dir := writeModule(t, map[string]string{
			"go.mod": "module example.com/old\n\ngo 1.27.0\n",
		})

		changed, err := rename(dir, "example.com/new")

		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod"}, changed)
		assert.Equal(t, "module example.com/new\n\ngo 1.27.0\n", readFile(t, dir, "go.mod"))
	})
}

// writeModule writes files, keyed by slash-separated path, into a new
// directory and returns it.
func writeModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	return dir
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	require.NoError(t, err)
	return string(content)
}
