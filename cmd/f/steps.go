package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/guard"
	"github.com/seanturner026/f/internal/shell"
)

// What the agent sees of a step's output: the tail, the whole log stays on disk.
const (
	stepNoteLines = 200
	stepNoteBytes = 16 << 10
)

// stepsAdd queues a command for the steps tab.
func stepsAdd(d deps, explicit, dir, why string, args []string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	cmd := strings.TrimSpace(strings.Join(args, " "))
	if len(args) > 1 {
		cmd = strings.Join(shell.QuoteAll(args), " ")
	}
	if cmd == "" {
		return errors.New("usage: f steps add [-d repo] [-m why] '<command>'")
	}
	if dir != "" {
		if fi, err := os.Stat(filepath.Join(feature.Dir(d.layout, name), dir)); err != nil || !fi.IsDir() {
			return fmt.Errorf("-d %s: not a directory of feature %s", dir, name)
		}
	}
	var st feature.Step
	if _, err := feature.UpdateSteps(d.layout, name, func(s *feature.Steps) error {
		st = s.Add(dir, cmd, why)
		return nil
	}); err != nil {
		return err
	}
	fmt.Printf("queued step %d; its result comes with the user's next prompt\n", st.ID)
	return nil
}

// stepsList prints the steps and how they went.
func stepsList(d deps, explicit string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	s, err := feature.LoadSteps(d.layout, name)
	if err != nil {
		return err
	}
	for _, st := range s.List {
		status := string(st.Status)
		if st.Status.Open() {
			status = "pending"
		}
		fmt.Printf("%d\t%s\t%s\t%s\n", st.ID, status, cmp.Or(st.Dir, "."), st.Cmd)
	}
	return nil
}

func stepsClear(d deps, explicit string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	return feature.ClearSteps(d.layout, name)
}

// stepsTab is the steps tab: the queued steps, run one key each.
type stepsTab struct {
	d      deps
	name   string
	rules  guard.Rules
	cursor int    // a step ID
	msg    string // the last action's result, under the list
}

func runStepsTab(ctx context.Context, d deps, name string) error {
	if !interactive() {
		return errors.New("f steps runs in a terminal (the steps tab)")
	}
	p, err := newGuardPaths()
	if err != nil {
		return err
	}
	rules, err := guard.LoadRules(p.rules)
	if err != nil {
		return err
	}
	t := &stepsTab{d: d, name: name, rules: rules}
	restore, err := rawTerminal()
	if err != nil {
		return err
	}
	defer restore()
	fmt.Print("\033[?25l")
	defer fmt.Print("\033[?25h")

	var seen time.Time
	draw := true
	for ctx.Err() == nil {
		if fi, err := os.Stat(feature.StepsPath(d.layout, name)); err == nil && !fi.ModTime().Equal(seen) {
			seen, draw = fi.ModTime(), true
		}
		s, err := feature.LoadSteps(d.layout, name)
		if err != nil {
			return err
		}
		t.fixCursor(s)
		if draw {
			fmt.Print("\033[H\033[2J" + strings.ReplaceAll(t.render(s), "\n", "\r\n"))
			draw = false
		}
		key := readKey()
		if key == "" {
			continue
		}
		draw = true
		if key == "q" {
			return nil
		}
		t.handle(key, s, restore)
	}
	return nil
}

// fixCursor keeps the cursor on a step: the first open one when it has none.
func (t *stepsTab) fixCursor(s feature.Steps) {
	if s.Get(t.cursor) != nil {
		return
	}
	t.cursor = 0
	for _, st := range s.List {
		if st.Status.Open() {
			t.cursor = st.ID
			return
		}
	}
	if n := len(s.List); n > 0 {
		t.cursor = s.List[n-1].ID
	}
}

func (t *stepsTab) move(s feature.Steps, by int) {
	for i, st := range s.List {
		if st.ID == t.cursor {
			if j := i + by; j >= 0 && j < len(s.List) {
				t.cursor = s.List[j].ID
			}
			return
		}
	}
}

// flag is why the guard would stop the agent running cmd ("" if it wouldn't):
// a step it flags needs y, not ⏎.
func (t *stepsTab) flag(cmd string) string {
	return guard.CheckCommand(cmd, t.rules).Reason
}

func (t *stepsTab) handle(key string, s feature.Steps, restore func()) {
	st := s.Get(t.cursor)
	t.msg = ""
	switch key {
	case "j", "\033[B":
		t.move(s, 1)
	case "k", "\033[A":
		t.move(s, -1)
	case "\r", "\n", "y":
		if st == nil {
			return
		}
		if reason := t.flag(st.Cmd); reason != "" && key != "y" {
			t.msg = red("guard: "+reason) + " · y runs it anyway"
			return
		}
		t.run(*st, restore, true)
	case "a":
		t.runRest(s, restore)
	case "s":
		if st != nil && st.Status.Open() {
			t.update(st.ID, func(st *feature.Step) { st.Status = feature.StepSkipped })
			t.note(fmt.Sprintf("f steps: the user skipped step %d: `%s`", st.ID, st.Cmd))
			t.move(s, 1)
		}
	case "e":
		if st != nil {
			t.edit(*st, restore)
		}
	}
}

// runRest runs the open steps from the cursor on, stopping at a failure or a
// step the guard flags.
func (t *stepsTab) runRest(s feature.Steps, restore func()) {
	started := false
	for _, st := range s.List {
		started = started || st.ID == t.cursor
		if !started || !st.Status.Open() {
			continue
		}
		t.cursor = st.ID
		if reason := t.flag(st.Cmd); reason != "" {
			t.msg = red("guard: "+reason) + " · y runs it"
			return
		}
		if run := t.run(st, restore, false); run.Exit != 0 {
			t.msg = red(fmt.Sprintf("step %d failed (exit %d): stopped", st.ID, run.Exit))
			return
		}
	}
	t.msg = "ran the rest"
}

// run runs st in the terminal (a real one: logins and prompts work), records
// the run, and queues its result for the agent. With pause it waits for a key
// before the list comes back over the output.
func (t *stepsTab) run(st feature.Step, restore func(), pause bool) feature.StepRun {
	l := t.d.layout
	log := feature.StepLogPath(l, t.name, st.ID)
	dir := filepath.Join(feature.Dir(l, t.name), st.Dir)
	restore()
	fmt.Print("\033[?25h\033[H\033[2J")
	fmt.Printf("%s %s\n\n", dim(cmp.Or(st.Dir, ".")+" $"), bold(st.Cmd))

	run := feature.StepRun{At: time.Now(), Log: log}
	err := os.MkdirAll(filepath.Dir(log), 0o755)
	if err == nil {
		c := exec.Command("script", scriptArgs(log, st.Cmd)...)
		c.Dir, c.Stdin, c.Stdout, c.Stderr = dir, os.Stdin, os.Stdout, os.Stderr
		err = c.Run()
	}
	_, _ = rawTerminal()
	run.Duration = time.Since(run.At).Round(100 * time.Millisecond)
	var exitErr *exec.ExitError
	switch {
	case errors.As(err, &exitErr):
		run.Exit = exitErr.ExitCode()
	case err != nil:
		run.Exit = -1
		_ = os.WriteFile(log, []byte(err.Error()+"\n"), 0o644)
	}

	t.update(st.ID, func(s *feature.Step) { s.Finish(run) })
	out, _ := os.ReadFile(log)
	t.note(stepNote(st, run, string(out)))
	status := green(fmt.Sprintf("exit 0 · %s", run.Duration))
	if run.Exit != 0 {
		status = red(fmt.Sprintf("exit %d · %s", run.Exit, run.Duration))
	}
	t.msg = fmt.Sprintf("step %d: %s", st.ID, status)
	if pause {
		fmt.Printf("\n%s %s\n", status, dim("· any key: back to the steps"))
		for readKey() == "" {
		}
	}
	fmt.Print("\033[?25l")
	if run.Exit == 0 {
		t.cursor = 0 // fixCursor moves on to the next open step
	}
	return run
}

// edit opens st's command in $EDITOR; the agent sees the original next to yours.
func (t *stepsTab) edit(st feature.Step, restore func()) {
	file := filepath.Join(filepath.Dir(feature.StepLogPath(t.d.layout, t.name, st.ID)), fmt.Sprintf("edit-%d.sh", st.ID))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.msg = red(err.Error())
		return
	}
	defer os.Remove(file)
	if err := os.WriteFile(file, []byte(st.Cmd+"\n"), 0o644); err != nil {
		t.msg = red(err.Error())
		return
	}
	editor := cmp.Or(os.Getenv("VISUAL"), cmp.Or(os.Getenv("EDITOR"), "nvim"))
	restore()
	c := exec.Command("sh", "-c", editor+` "$1"`, "editor", file)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := c.Run()
	_, _ = rawTerminal()
	fmt.Print("\033[?25l")
	if err != nil {
		t.msg = red("edit: " + err.Error())
		return
	}
	raw, err := os.ReadFile(file)
	if cmd := strings.TrimSpace(string(raw)); err == nil && cmd != "" {
		t.update(st.ID, func(s *feature.Step) { s.Edit(cmd) })
	}
}

func (t *stepsTab) update(id int, fn func(*feature.Step)) {
	_, err := feature.UpdateSteps(t.d.layout, t.name, func(s *feature.Steps) error {
		if st := s.Get(id); st != nil {
			fn(st)
		}
		return nil
	})
	if err != nil {
		t.msg = red(err.Error())
	}
}

func (t *stepsTab) note(n string) {
	if err := feature.AddSyncNotes(t.d.layout, t.name, n); err != nil {
		t.msg = red("note for the agent: " + err.Error())
	}
}

func (t *stepsTab) render(s feature.Steps) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n\n", bold(t.name), dim("· steps"))
	if len(s.List) == 0 {
		b.WriteString(dim("No steps. The agent queues them with f steps add.") + "\n")
	}
	for _, st := range s.List {
		pointer := "  "
		if st.ID == t.cursor {
			pointer = bold("› ")
		}
		mark, result := dim("·"), ""
		switch st.Status {
		case feature.StepDone:
			mark, result = green("✓"), dim(st.Run.Duration.String())
		case feature.StepFailed:
			mark, result = red("✗"), red(fmt.Sprintf("exit %d", st.Run.Exit))
		case feature.StepSkipped:
			mark, result = dim("–"), dim("skipped")
		}
		fmt.Fprintf(&b, "%s%s %3d  %-10s %s  %s\n", pointer, mark, st.ID, dim(cmp.Or(st.Dir, ".")), st.Cmd, result)
		if st.ID != t.cursor {
			continue
		}
		indent := strings.Repeat(" ", 9)
		if st.Why != "" {
			fmt.Fprintf(&b, "%s%s\n", indent, dim(st.Why))
		}
		if st.EditedFrom != "" {
			fmt.Fprintf(&b, "%s%s\n", indent, dim("edited from: "+st.EditedFrom))
		}
		if reason := t.flag(st.Cmd); reason != "" {
			fmt.Fprintf(&b, "%s%s\n", indent, red("guard: "+reason))
		}
	}
	b.WriteString("\n" + dim("⏎ run · a run the rest · s skip · e edit · j/k move · q quit") + "\n")
	if t.msg != "" {
		b.WriteString(t.msg + "\n")
	}
	return b.String()
}

// stepNote is what the agent reads about a run, with the user's next prompt.
func stepNote(st feature.Step, run feature.StepRun, log string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "f steps: the user ran step %d in %s: exit %d after %s.\n", st.ID, cmp.Or(st.Dir, "the feature dir"), run.Exit, run.Duration)
	if st.EditedFrom != "" {
		fmt.Fprintf(&b, "They edited it first; you queued: `%s`\n", st.EditedFrom)
	}
	fmt.Fprintf(&b, "$ %s\n```\n%s\n```\nFull output: %s", st.Cmd, logTail(log, stepNoteLines, stepNoteBytes), run.Log)
	return b.String()
}

var (
	ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][0-9A-Za-z]`)
	scriptEOF  = regexp.MustCompile(`\^D\x08+`)
)

// logTail is the last lines of a terminal recording as plain text: no colors,
// and a line redrawn with \r (progress bars) as it ended up.
func logTail(log string, lines, max int) string {
	log = scriptEOF.ReplaceAllString(ansiEscape.ReplaceAllString(log, ""), "")
	out := strings.Split(strings.TrimRight(log, "\r\n"), "\n")
	for i, l := range out {
		l = strings.TrimRight(l, "\r")
		out[i] = l[strings.LastIndex(l, "\r")+1:]
	}
	cut := false
	if len(out) > lines {
		out, cut = out[len(out)-lines:], true
	}
	text := strings.Join(out, "\n")
	if len(text) > max {
		text, cut = text[len(text)-max:], true
	}
	if cut {
		text = "[…earlier output cut]\n" + text
	}
	return text
}

// scriptArgs records cmd's terminal session into log with script(1).
func scriptArgs(log, cmd string) []string {
	if runtime.GOOS == "darwin" {
		return []string{"-q", log, "bash", "-c", cmd}
	}
	return []string{"-q", "-e", "-c", "bash -c " + shell.Quote(cmd), log}
}

// rawTerminal reads keys one at a time without echo, returning from a read
// after half a second without input (readKey: ""), so the list can refresh.
func rawTerminal() (restore func(), err error) {
	saved, err := stty("-g")
	if err != nil {
		return nil, fmt.Errorf("terminal: %w", err)
	}
	if _, err := stty("-icanon", "-echo", "min", "0", "time", "5"); err != nil {
		return nil, fmt.Errorf("terminal: %w", err)
	}
	return func() { _, _ = stty(saved) }, nil
}

// readKey returns the next key press ("\033[A" for an arrow), or "" after the
// read times out.
func readKey() string {
	buf := make([]byte, 8)
	n, err := os.Stdin.Read(buf)
	if err != nil && !errors.Is(err, io.EOF) {
		time.Sleep(500 * time.Millisecond)
	}
	return string(buf[:n])
}
