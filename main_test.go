package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	for _, tt := range []struct {
		name       string
		args       []string // after -C and the module's directory
		wantStatus int
		wantStdout string
		wantStderr string // a part of it
	}{
		{
			name:       "a rename",
			args:       []string{"example.com/new"},
			wantStatus: 0,
			wantStdout: "rename-module: the module is now example.com/new (1 files changed)\n",
		},
		{
			name:       "a refused rename",
			args:       []string{"example.com/old"},
			wantStatus: 1,
			wantStderr: "rename-module: the module is already example.com/old\n",
		},
		{
			name:       "no new path",
			wantStatus: 2,
			wantStderr: "usage: rename-module [-C dir] new/module/path\n",
		},
		{
			name:       "a request for help",
			args:       []string{"-h"},
			wantStatus: 0,
			wantStderr: "usage: rename-module [-C dir] new/module/path\n",
		},
		{
			name:       "an unknown flag",
			args:       []string{"-force", "example.com/new"},
			wantStatus: 2,
			wantStderr: "usage: rename-module [-C dir] new/module/path\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeModule(t, map[string]string{
				"go.mod": "module example.com/old\n\ngo 1.27.0\n",
			})
			var stdout, stderr strings.Builder

			status := run(append([]string{"-C", dir}, tt.args...), &stdout, &stderr)

			assert.Equal(t, tt.wantStatus, status)
			assert.Equal(t, tt.wantStdout, stdout.String())
			assert.Contains(t, stderr.String(), tt.wantStderr)
		})
	}
}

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

	t.Run("imports of the module's packages name the new path", func(t *testing.T) {
		dir := writeModule(t, map[string]string{
			"go.mod": "module example.com/old\n\ngo 1.27.0\n",
			"main.go": `package main

import (
	"fmt"

	"example.com/old/internal/greeting"
)

func main() { fmt.Println(greeting.Hello) }
`,
			"internal/greeting/greeting.go": `package greeting

const Hello = "hello"
`,
		})

		changed, err := rename(dir, "example.com/new")

		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod", "main.go"}, changed)
		assert.Equal(t, `package main

import (
	"fmt"

	"example.com/new/internal/greeting"
)

func main() { fmt.Println(greeting.Hello) }
`, readFile(t, dir, "main.go"))
	})

	t.Run("sqlc's import overrides name the new path", func(t *testing.T) {
		dir := writeModule(t, map[string]string{
			"go.mod": "module example.com/old\n\ngo 1.27.0\n",
			"internal/database/sqlc.yaml": `version: "2"
sql:
  - gen:
      go:
        overrides:
          - column: deliverables.extracted
            go_type:
              import: example.com/old/internal/database
              type: TermsRow
`,
		})

		changed, err := rename(dir, "example.com/new")

		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod", "internal/database/sqlc.yaml"}, changed)
		assert.Equal(t, `version: "2"
sql:
  - gen:
      go:
        overrides:
          - column: deliverables.extracted
            go_type:
              import: example.com/new/internal/database
              type: TermsRow
`, readFile(t, dir, "internal/database/sqlc.yaml"))
	})

	t.Run("files the go command does not count as the module's are left alone", func(t *testing.T) {
		const stray = `package stray

import "example.com/old/internal/greeting"
`
		dir := writeModule(t, map[string]string{
			"go.mod":                              "module example.com/old\n\ngo 1.27.0\n",
			".claude/worktrees/topic/stray.go":    stray,
			"_attic/stray.go":                     stray,
			"internal/greeting/testdata/stray.go": stray,
			"vendor/example.com/dep/stray.go":     stray,
			"tools/go.mod":                        "module example.com/tools\n\ngo 1.27.0\n",
			"tools/stray.go":                      stray,
		})

		changed, err := rename(dir, "example.com/new")

		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod"}, changed)
	})
}

func TestRename_refusals(t *testing.T) {
	const importer = `package main

import _ "example.com/old/internal/greeting"

func main() {}
`
	for _, tt := range []struct {
		name    string
		to      string
		files   map[string]string
		wantErr string
	}{
		{
			name:    "the path the module already has",
			to:      "example.com/old",
			wantErr: "already example.com/old",
		},
		{
			name:    "a path that is not a module path",
			to:      "example.com/has space",
			wantErr: "malformed import path",
		},
		{
			name:    "a Go file that does not parse",
			to:      "example.com/new",
			files:   map[string]string{"internal/broken/broken.go": "package broken\n\nfunc {\n"},
			wantErr: "internal/broken/broken.go",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{
				"go.mod":  "module example.com/old\n\ngo 1.27.0\n",
				"main.go": importer,
			}
			for name, content := range tt.files {
				files[name] = content
			}
			dir := writeModule(t, files)

			changed, err := rename(dir, tt.to)

			require.ErrorContains(t, err, tt.wantErr)
			assert.Empty(t, changed)
			for name, content := range files {
				assert.Equal(t, content, readFile(t, dir, name), name)
			}
		})
	}
}

func TestRewriteGo(t *testing.T) {
	for _, tt := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "an import of the module's root package",
			src: `package p

import "example.com/old"
`,
			want: `package p

import "example.com/new"
`,
		},
		{
			name: "a named import",
			src: `package p

import greeting "example.com/old/internal/greeting"
`,
			want: `package p

import greeting "example.com/new/internal/greeting"
`,
		},
		{
			name: "another module whose path starts the same",
			src: `package p

import (
	"example.com/older/pkg"
	"example.com/old.v2/pkg"
)
`,
			want: `package p

import (
	"example.com/older/pkg"
	"example.com/old.v2/pkg"
)
`,
		},
		{
			name: "imports the new path sorts ahead of",
			src: `package p

import (
	"fmt"

	"example.com/nut/shell"
	"example.com/old/internal/greeting"
)
`,
			want: `package p

import (
	"fmt"

	"example.com/new/internal/greeting"
	"example.com/nut/shell"
)
`,
		},
		{
			name: "a string that is the path of one of the module's packages",
			src: `package p

var (
	parser = "example.com/old/internal/pdfinfo"
	root   = ` + "`example.com/old`" + `
)
`,
			want: `package p

var (
	parser = "example.com/new/internal/pdfinfo"
	root   = ` + "`example.com/new`" + `
)
`,
		},
		{
			name: "a string that only mentions the module",
			src: `package p

// Package p is part of example.com/old.
var (
	link = "https://example.com/old/internal/pdfinfo"
	note = "see example.com/old"
)
`,
			want: `package p

// Package p is part of example.com/old.
var (
	link = "https://example.com/old/internal/pdfinfo"
	note = "see example.com/old"
)
`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := rewriteGo([]byte(tt.src), "example.com/old", "example.com/new")

			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

func TestRewriteConfig(t *testing.T) {
	for _, tt := range []struct {
		name string
		src  string
		want string
	}{
		{
			name: "an import in sqlc.json",
			src:  `{"go_type": {"import": "example.com/old/internal/database", "type": "TermsRow"}}`,
			want: `{"go_type": {"import": "example.com/new/internal/database", "type": "TermsRow"}}`,
		},
		{
			name: "an import of the module's root package",
			src:  "import: example.com/old\n",
			want: "import: example.com/new\n",
		},
		{
			name: "another module whose path starts the same",
			src:  "import: example.com/older/pkg\nimport: example.com/old.v2/pkg\n",
			want: "import: example.com/older/pkg\nimport: example.com/old.v2/pkg\n",
		},
		{
			name: "a URL",
			src:  "# See https://example.com/old/issues/1 and mirror.example.com/old.\n",
			want: "# See https://example.com/old/issues/1 and mirror.example.com/old.\n",
		},
		{
			name: "the path as the first and the last thing in the file",
			src:  "example.com/old/internal/database and example.com/old",
			want: "example.com/new/internal/database and example.com/new",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := rewriteConfig([]byte(tt.src), "example.com/old", "example.com/new")

			require.NoError(t, err)
			assert.Equal(t, tt.want, string(got))
		})
	}
}

// The characters on each side of an occurrence decide whether it is this
// module's path. Those tried here sit at the ends of the ranges a path
// element may hold, and just outside them.
func TestRewriteConfig_neighbours(t *testing.T) {
	const (
		from, to       = "example.com/old", "example.com/new"
		elementChars   = "azAZ09-._~"
		besideElements = "`{@[: \"\n"
	)
	for _, tt := range []struct {
		name        string
		before      string // each of these is tried just before the path
		after       string // each of these is tried just after the path
		wantRewrite bool
	}{
		{name: "after a character of a path element", before: elementChars, wantRewrite: false},
		{name: "after a slash", before: "/", wantRewrite: false},
		{name: "after any other character", before: besideElements, wantRewrite: true},
		{name: "before a character of a path element", after: elementChars, wantRewrite: false},
		{name: "before a slash", after: "/", wantRewrite: true},
		{name: "before any other character", after: besideElements, wantRewrite: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cases [][2]string // a source, and the same with the new path
			for _, c := range tt.before {
				cases = append(cases, [2]string{string(c) + from, string(c) + to})
			}
			for _, c := range tt.after {
				cases = append(cases, [2]string{from + string(c), to + string(c)})
			}
			for _, c := range cases {
				src, want := c[0], c[0]
				if tt.wantRewrite {
					want = c[1]
				}

				got, err := rewriteConfig([]byte(src), from, to)

				require.NoError(t, err)
				assert.Equal(t, want, string(got), "rewriteConfig(%q)", src)
			}
		})
	}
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
