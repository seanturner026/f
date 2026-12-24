package main

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/tracing"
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

func TestNextRun(t *testing.T) {
	t.Parallel()
	// The prompt's own mark (D with no C before it), the typed command, its
	// output, the end mark, then the next prompt.
	rec := "\x1b]133;D;0\x07~ » ls /nope\r\n\x1b]133;C\x07ls: /nope: No such file\r\n\x1b]133;D;1\x07~ » "
	run, done := nextRun(rec)
	if !done || run.exit != 1 || run.out != "ls: /nope: No such file\r\n" || rec[run.end:] != "~ » " {
		t.Errorf("nextRun = %+v, %v", run, done)
	}
	if _, done := nextRun("~ » sleep 9\r\n\x1b]133;C\x07"); done {
		t.Error("done before the end mark")
	}
}

// ran is a finished command as the runner shell records it.
func ran(cmd, out string, exit string) string {
	return "\x1b]133;C;f=" + base64.StdEncoding.EncodeToString([]byte(cmd)) + "\x07" + out + "\x1b]133;D;" + exit + "\x07~ » "
}

func TestNoteOwn(t *testing.T) {
	t.Parallel()
	l := feature.NewLayout(t.TempDir())
	log := shellLog(l, "feat")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	tab := &runnerTab{ctx: t.Context(), d: deps{layout: l}, name: "feat"}
	// look records rec as the whole log and returns the notes it led to.
	look := func(rec string) string {
		t.Helper()
		if err := os.WriteFile(log, []byte(rec), 0o644); err != nil {
			t.Fatal(err)
		}
		tab.noteOwn()
		notes, err := feature.TakeSyncNotes(l, "feat")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(notes, "\n")
	}

	rec := ran("aws sts get-caller-identity", "denied\r\n", "1") + ran(" echo hunter2", "hunter2\r\n", "0") +
		ran("vim x", altScreen+"~~~", "0") + "\x1b]133;C\x07old shell\x1b]133;D;0\x07"
	got := look(rec)
	for _, want := range []string{"exit 1.\n$ aws sts get-caller-identity\n```\ndenied\n```", "$ vim x\n```\n(full-screen"} {
		if !strings.Contains(got, want) {
			t.Errorf("notes lack %q:\n%s", want, got)
		}
	}
	for _, no := range []string{"hunter2", "~~~", "old shell"} {
		if strings.Contains(got, no) {
			t.Errorf("notes have %q:\n%s", no, got)
		}
	}
	if got := look(rec); got != "" {
		t.Errorf("noted twice:\n%s", got)
	}

	// A queued step has its own note, so its output isn't yours.
	_, span := tracing.Unit(t.Context(), "test")
	tab.running = &pending{id: 1, offset: int64(len(rec)), span: span}
	rec += ran("step", "from the step\r\n", "1")
	if err := os.WriteFile(log, []byte(rec), 0o644); err != nil {
		t.Fatal(err)
	}
	if !tab.poll() {
		t.Fatal("the step didn't finish")
	}
	if got := look(rec); strings.Contains(got, "their own command") {
		t.Errorf("a step was noted as the user's:\n%s", got)
	}

	if got := look(ran("ls", "a\r\n", "0")); !strings.Contains(got, "$ ls\n") {
		t.Errorf("a new shell's recording wasn't read from its start:\n%s", got)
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

// typedKeys records what the runner sends to the shell pane.
type typedKeys struct{ sent []string }

func (r *typedKeys) Run(_ context.Context, _, _ string, args ...string) (string, error) {
	r.sent = append(r.sent, args[len(args)-1])
	return "", nil
}

func TestTypeToStep(t *testing.T) {
	t.Parallel()
	l := feature.NewLayout(t.TempDir())
	log := shellLog(l, "feat")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	record := func(s string) {
		if err := os.WriteFile(log, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := &typedKeys{}
	tab := &runnerTab{ctx: t.Context(), d: deps{layout: l, run: run}, name: "feat"}
	if tab.typeToStep("s") {
		t.Error("nothing running: the key is the list's")
	}

	_, span := tracing.Unit(t.Context(), "test")
	tab.running = &pending{id: 1, span: span}
	record("\x1b]133;C\x07sure? [y/n] ")
	for _, k := range []string{"y", "\x03", "q"} {
		if !tab.typeToStep(k) {
			t.Errorf("%q went to the list while a step runs", k)
		}
	}
	record("\x1b]133;C\x07sure? [y/n] y\r\n\x1b]133;D;0\x07")
	for _, k := range []string{"s", "\r"} { // the step ended mid-word
		if !tab.typeToStep(k) {
			t.Errorf("leftover %q went to the list", k)
		}
	}
	if want := []string{"y", "\x03", "q"}; !slices.Equal(run.sent, want) {
		t.Errorf("sent %q, want %q", run.sent, want)
	}
	tab.typed = time.Now().Add(-2 * typingGap)
	if tab.typeToStep("s") {
		t.Error("the list should have its keys back after a pause")
	}
}
