package main

import (
	"os"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// TestCommandsDescribed: every command needs a Usage, which the lists show.
func TestCommandsDescribed(t *testing.T) {
	var walk func(c *cli.Command, path string)
	walk = func(c *cli.Command, path string) {
		for _, sub := range c.Commands {
			if sub.Usage == "" {
				t.Errorf("%s %s has no Usage", path, sub.Name)
			}
			walk(sub, path+" "+sub.Name)
		}
	}
	walk(newApp(deps{}), "f")
}

// TestAgentsCommands keeps AGENTS.md's command list in step with the command
// tree. UPDATE_DOCS=1 (just docs) rewrites it.
func TestAgentsCommands(t *testing.T) {
	const path = "../../AGENTS.md"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	begin, end := strings.Index(doc, docsBegin), strings.Index(doc, docsEnd)
	if begin < 0 || end < begin {
		t.Fatalf("AGENTS.md has no command list between %q and %q", docsBegin, docsEnd)
	}
	want := commandDocs(newApp(deps{}))
	got := doc[begin : end+len(docsEnd)]
	if got == want {
		return
	}
	if os.Getenv("UPDATE_DOCS") != "" {
		if err := os.WriteFile(path, []byte(doc[:begin]+want+doc[end+len(docsEnd):]), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Error("AGENTS.md's command list is out of date with cmd/f/main.go: run `just docs`")
}
