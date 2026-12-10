// Command rename-module changes the path of the Go module it is run in.
//
//	go run ./cmd/rename-module example.com/new/path
//
// Run it at the module root, or name the root with -C.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
)

func main() {
	dir := flag.String("C", ".", "the module's root directory")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "usage: rename-module [-C dir] new/module/path")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	changed, err := rename(*dir, flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "rename-module:", err)
		os.Exit(1)
	}
	fmt.Printf("rename-module: the module is now %s (%d files changed)\n", flag.Arg(0), len(changed))
}

// rename makes to the path of the module rooted at dir and returns the files
// it changed, as slash-separated paths relative to dir.
func rename(dir, to string) ([]string, error) {
	edit := exec.Command("go", "mod", "edit", "-module="+to) // #nosec G204 -- to is this program's own argument
	edit.Dir = dir
	if out, err := edit.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("setting the module path in go.mod: %w: %s", err, out)
	}
	return []string{"go.mod"}, nil
}
