package main

import (
	"strings"
	"testing"

	"github.com/seanturner026/f/internal/feature"
)

func TestLogTail(t *testing.T) {
	t.Parallel()
	log := "\x1b[32mok\x1b[0m\r\nDownloading 10%\rDownloading 100%\r\n"
	if got, want := logTail(log, 10, 1000), "ok\nDownloading 100%"; got != want {
		t.Errorf("logTail = %q, want %q", got, want)
	}
	// zsh's PROMPT_SP pads the line before the next prompt with spaces.
	if got := logTail("local-dev-q\r\n            \r \r", 10, 1000); got != "local-dev-q" {
		t.Errorf("prompt padding kept: %q", got)
	}
	if got := logTail("\r\n  ", 10, 1000); got != "(no output)" {
		t.Errorf("empty output: %q", got)
	}
	sp := "set two steps ago\r\n\x1b[1m\x1b[7m%\x1b[27m\x1b[1m\x1b[0m" + strings.Repeat(" ", 40) + "\r \r"
	if got := logTail(sp, 10, 1000); got != "set two steps ago" {
		t.Errorf("zsh's %% mark kept: %q", got)
	}
	long := strings.Repeat("line\n", 5)
	if got := logTail(long, 2, 1000); got != "[…earlier output cut]\nline\nline" {
		t.Errorf("cut to 2 lines: %q", got)
	}
}

func TestSplitKeys(t *testing.T) {
	t.Parallel()
	if got := splitKeys("j\r"); len(got) != 2 || got[0] != "j" || got[1] != "\r" {
		t.Errorf("splitKeys(j⏎) = %q", got)
	}
	if got := splitKeys("\033[B"); len(got) != 1 {
		t.Errorf("an arrow split: %q", got)
	}
}

func TestCutOutput(t *testing.T) {
	t.Parallel()
	// The prompt's own mark (D with no C before it), the typed command, its
	// output, the end mark, then the next prompt.
	rec := "\x1b]133;D;0\x07~ » ls /nope\r\n\x1b]133;C\x07ls: /nope: No such file\r\n\x1b]133;D;1\x07~ » "
	out, exit, done := cutOutput(rec)
	if !done || exit != 1 || out != "ls: /nope: No such file\r\n" {
		t.Errorf("cutOutput = %q, %d, %v", out, exit, done)
	}
	if _, _, done := cutOutput("~ » sleep 9\r\n\x1b]133;C\x07"); done {
		t.Error("done before the end mark")
	}
}

func TestStepNote(t *testing.T) {
	t.Parallel()
	st := feature.Step{ID: 3, Cmd: "kubectl get pods -n b", EditedFrom: "kubectl get pods -n a"}
	note := stepNote(st, feature.StepRun{Exit: 1, Log: "/x/3.log"}, "boom\n")
	for _, want := range []string{"step 3: exit 1.", "you queued: `kubectl get pods -n a`", "$ kubectl get pods -n b\n```\nboom\n```", "Full output: /x/3.log"} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
}

func TestRunnerRender(t *testing.T) {
	t.Parallel()
	var s feature.Steps
	for range 20 {
		s.Add("echo hi", "")
	}
	tab := &runnerTab{name: "feat", cursor: 18}
	plain := func(out string) []string { return strings.Split(ansiEscape.ReplaceAllString(out, ""), "\n") }

	wide := plain(tab.render(s, 10, 100))
	if len(wide) != 10 || !strings.HasSuffix(wide[0], "18/20") {
		t.Errorf("wide: %d lines, header %q", len(wide), wide[0])
	}
	if !strings.Contains(wide[2], "run remaining") && !strings.Contains(strings.Join(wide, "\n"), "a    run remaining") {
		t.Errorf("wide: no key column:\n%s", strings.Join(wide, "\n"))
	}
	narrow := plain(tab.render(s, 10, 50))
	if len(narrow) != 10 || !strings.HasPrefix(narrow[9], "⏎: run · a: run remaining") {
		t.Errorf("narrow: keys not on the last line:\n%s", strings.Join(narrow, "\n"))
	}
}
