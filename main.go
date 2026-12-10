// Command rename-module changes the path of a Go module:
//
//	rename-module [-C dir] new/module/path
//
// Run it at the module's root, or name the root with -C. It rewrites
//
//   - the module line in go.mod,
//   - every Go string literal that is the path of the module or of a package
//     in it: the imports, and the package paths tests compare against,
//   - the imports in sqlc's configuration (sqlc.yaml, sqlc.yml, sqlc.json).
//
// It leaves alone what the go command does not count as the module's
// packages (directories named with a leading "." or "_", testdata, vendor,
// nested modules), and comments, documentation and repository URLs. It
// writes nothing unless the new path is a module path and every Go file
// parses.
//
// It reads and edits go.mod with the go command, which must be on PATH.
// Afterwards, regenerate any generated code and run the module's tests.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the command: it renames the module as args say, reports on stdout
// and stderr, and returns the exit status (2 for a mistake in args).
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("rename-module", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("C", ".", "the module's root directory")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: rename-module [-C dir] new/module/path")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 1 {
		flags.Usage()
		return 2
	}
	changed, err := rename(*dir, flags.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "rename-module:", err)
		return 1
	}
	fmt.Fprintf(stdout, "rename-module: the module is now %s (%d files changed)\n", flags.Arg(0), len(changed))
	return 0
}

// rename makes to the path of the module rooted at dir and returns the files
// it changed, as slash-separated paths relative to dir. It writes nothing
// unless to is a module path and every Go file parses.
func rename(dir, to string) ([]string, error) {
	from, err := modulePath(dir)
	if err != nil {
		return nil, err
	}
	if to == from {
		return nil, fmt.Errorf("the module is already %s", from)
	}
	// A root keeps every read and write inside the module, whatever links
	// the tree holds.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer closeAndIgnoreError(root)
	rewritten, err := rewriteTree(root, from, to)
	if err != nil {
		return nil, err
	}

	edit := exec.Command("go", "mod", "edit", "-module="+to) // #nosec G204 -- to is this program's own argument
	edit.Dir = dir
	if out, err := edit.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("setting the module path in go.mod: %w: %s", err, out)
	}
	changed := []string{"go.mod"}
	for _, file := range rewritten {
		if err := root.WriteFile(file.name, file.content, file.mode); err != nil {
			return changed, fmt.Errorf("writing %s: %w", file.name, err)
		}
		changed = append(changed, file.name)
	}
	return changed, nil
}

func closeAndIgnoreError(c io.Closer) {
	_ = c.Close()
}

// modulePath reads the module path from the go.mod in dir.
func modulePath(dir string) (string, error) {
	read := exec.Command("go", "mod", "edit", "-json")
	read.Dir = dir
	out, err := read.Output()
	if err != nil {
		return "", fmt.Errorf("reading go.mod in %s: %w", dir, err)
	}
	var mod struct{ Module struct{ Path string } }
	if err := json.Unmarshal(out, &mod); err != nil {
		return "", fmt.Errorf("reading go.mod in %s: %w", dir, err)
	}
	return mod.Module.Path, nil
}

// A file is one whose content the rename changes.
type file struct {
	name    string // slash-separated, relative to the module root
	content []byte
	mode    fs.FileMode
}

// rewriteTree returns, in walk order, the files of the module at root that
// name the module from, with their content rewritten to name to.
func rewriteTree(root *os.Root, from, to string) ([]file, error) {
	var rewritten []file
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name != "." && outsideModule(root, name) {
				return fs.SkipDir
			}
			return nil
		}
		var rewrite func(src []byte, from, to string) ([]byte, error)
		switch {
		case path.Ext(name) == ".go":
			rewrite = rewriteGo
		case slices.Contains(sqlcConfigNames, entry.Name()):
			rewrite = rewriteConfig
		default:
			return nil
		}
		src, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		out, err := rewrite(src, from, to)
		if err != nil {
			return fmt.Errorf("rewriting %s: %w", name, err)
		}
		if bytes.Equal(out, src) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rewritten = append(rewritten, file{name: name, content: out, mode: info.Mode().Perm()})
		return nil
	})
	return rewritten, err
}

// outsideModule reports whether the go command leaves the directory dir of
// root out of the module's packages: a name starting with "." or "_",
// testdata, vendor, or another module's root.
func outsideModule(root *os.Root, dir string) bool {
	name := path.Base(dir)
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || name == "testdata" || name == "vendor" {
		return true
	}
	_, err := root.Stat(path.Join(dir, "go.mod"))
	return err == nil
}

// rewriteGo returns the Go source src with every string literal that holds
// the module path from, or a path inside that module, holding to in its
// place. Import paths are such literals; so is a package path a test compares
// against. A file it changes is formatted as gofmt would, which puts its
// imports back in order.
func rewriteGo(src []byte, from, to string) ([]byte, error) {
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var paths []int // offsets in src of each path to replace
	ast.Inspect(parsed, func(node ast.Node) bool {
		if lit, ok := node.(*ast.BasicLit); ok && lit.Kind == token.STRING && inModule(lit.Value, from) {
			paths = append(paths, fset.Position(lit.Pos()).Offset+1)
		}
		return true
	})
	if len(paths) == 0 {
		return src, nil
	}
	out := src
	// Last first, so the offsets before it still hold.
	for _, start := range slices.Backward(paths) {
		out = slices.Concat(out[:start], []byte(to), out[start+len(from):])
	}
	return format.Source(out)
}

// sqlcConfigNames are the file names sqlc reads its configuration from. Its
// go_type overrides import the module's packages by path.
var sqlcConfigNames = []string{"sqlc.yaml", "sqlc.yml", "sqlc.json"}

// rewriteConfig returns the configuration file src with the module path from
// replaced by to wherever it stands as the start of an import path: not as
// the tail of a longer path such as a URL, and not as the first part of
// another module's name.
func rewriteConfig(src []byte, from, to string) ([]byte, error) {
	var out []byte
	copied := 0 // src[:copied] is already in out
	for searched := 0; ; {
		i := bytes.Index(src[searched:], []byte(from))
		if i < 0 {
			break
		}
		start, end := searched+i, searched+i+len(from)
		searched = end
		tailOfLonger := start > 0 && (src[start-1] == '/' || inPathElement(src[start-1]))
		startOfLonger := end < len(src) && inPathElement(src[end])
		if tailOfLonger || startOfLonger {
			continue
		}
		out = append(append(out, src[copied:start]...), to...)
		copied = end
	}
	if copied == 0 {
		return src, nil
	}
	return append(out, src[copied:]...), nil
}

// inPathElement reports whether b can be part of one element of a module
// path (golang.org/ref/mod#go-mod-file-ident).
func inPathElement(b byte) bool {
	return 'a' <= b && b <= 'z' ||
		'A' <= b && b <= 'Z' ||
		'0' <= b && b <= '9' ||
		strings.IndexByte("-._~", b) >= 0
}

// inModule reports whether the string literal lit, quotes included, holds the
// module path or a path inside the module.
func inModule(lit, module string) bool {
	quote := lit[:1]
	rest, ok := strings.CutPrefix(lit[1:], module)
	return ok && (rest == quote || strings.HasPrefix(rest, "/"))
}
