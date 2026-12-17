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
	if got := splitKeys("\033[<65;10;3M\033[<65;10;3Mj\033[A"); len(got) != 2 || got[0] != "j" || got[1] != "\033[A" {
		t.Errorf("wheel reports not dropped: %q", got)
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
		s.Add("echo hi", "say hi")
	}
	long := s.Add("kubectl -n payments rollout restart deployment/api-gateway-canary && kubectl -n payments rollout status deployment/api-gateway-canary", "")
	tab := &runnerTab{name: "feat", cursor: 18}
	plain := func(out string) string { return ansiEscape.ReplaceAllString(out, "") }

	wide := plain(tab.render(s, 12, 100))
	lines := strings.Split(wide, "\n")
	if len(lines) != 12 || !strings.Contains(lines[0], "18/21") {
		t.Errorf("wide: %d lines, header %q", len(lines), lines[0])
	}
	if !strings.Contains(lines[0], "│ say hi") || strings.Contains(wide, "│ echo hi") {
		t.Errorf("wide: the details should have why, not the command the list shows in full:\n%s", wide)
	}
	if !strings.HasSuffix(lines[11], "q    quit") {
		t.Errorf("wide: keys not at the bottom right:\n%s", wide)
	}

	tab.cursor = long.ID
	wide = plain(tab.render(s, 12, 100))
	col := func(l string) int { return len([]rune(l[:strings.Index(l, "│")])) }
	for _, l := range strings.Split(wide, "\n") {
		if col(l) != col(lines[1]) {
			t.Errorf("divider moved on %q", l)
		}
	}
	if strings.Contains(wide, "…") || strings.Contains(wide, "│ kubectl") || !strings.Contains(wide, "-n payments rollout status") {
		t.Errorf("wide: the cursor's long command should wrap in the list, not show on the right:\n%s", wide)
	}
	tab.cursor = 20
	if wide := plain(tab.render(s, 12, 100)); !strings.Contains(wide, "kubectl -n payments rollout restart dep…") {
		t.Errorf("wide: a long command off the cursor should be cut:\n%s", wide)
	}
	tab.cursor = long.ID
	wide = plain(tab.render(s, 12, 100))

	narrow := strings.Split(plain(tab.render(s, 12, 50)), "\n")
	if len(narrow) != 12 || !strings.HasPrefix(narrow[11], "⏎: run · a: run remaining") {
		t.Errorf("narrow: keys not on the last line:\n%s", strings.Join(narrow, "\n"))
	}
}

func TestWrap(t *testing.T) {
	t.Parallel()
	got := wrap("one two three four abcdefghijklmnop", 10)
	want := []string{"one two", "three four", "abcdefghij", "klmnop"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wrap = %q, want %q", got, want)
	}
}
