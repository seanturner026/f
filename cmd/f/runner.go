package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/guard"
	"github.com/seanturner026/f/internal/herdr"
	"github.com/seanturner026/f/internal/shell"
	"github.com/seanturner026/f/internal/term"
	"github.com/seanturner026/f/internal/tracing"
)

// What the agent sees of a step's output: the tail, the whole log stays on disk.
const (
	stepNoteLines = 200
	stepNoteBytes = 16 << 10
	// Less for your own commands: there can be many between two prompts.
	ownNoteLines = 50
	ownNoteBytes = 4 << 10
)

// listShare is the list pane's share of the runner tab; its shell gets the rest.
const listShare = 0.33

// runnerAdd queues a command for the runner tab.
func runnerAdd(d deps, explicit, why string, args []string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	cmd := strings.TrimSpace(strings.Join(args, " "))
	if len(args) > 1 {
		cmd = strings.Join(shell.QuoteAll(args), " ")
	}
	if cmd == "" {
		return errors.New("usage: f runner add [-m why] '<command>'")
	}
	var st feature.Step
	if _, err := feature.UpdateSteps(d.layout, name, func(s *feature.Steps) error {
		st = s.Add(cmd, why)
		return nil
	}); err != nil {
		return err
	}
	fmt.Printf("queued step %d; its result comes with the user's next prompt\n", st.ID)
	return nil
}

// runnerList prints the steps and how they went.
func runnerList(d deps, explicit string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	s, err := feature.LoadSteps(d.layout, name)
	if err != nil {
		return err
	}
	for _, st := range s.List {
		fmt.Printf("%d\t%s\t%s\n", st.ID, cmp.Or(string(st.Status), "pending"), st.Cmd)
	}
	return nil
}

func runnerClear(d deps, explicit string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	return feature.ClearSteps(d.layout, name)
}

// The runner shell marks each command with OSC 133 (C;f=<base64 command>: output
// starts, D;<exit>: it finished); script records them in order with the output.
const runnerZshrc = `ZDOTDIR=$HOME
[[ -r ~/.zshrc ]] && source ~/.zshrc
_f_runner_preexec() { print -n "\e]133;C;f=$(print -rn -- "$1" | base64 | tr -d '\n')\a" }
_f_runner_precmd() { print -n "\e]133;D;$?\a" }
preexec_functions+=(_f_runner_preexec)
precmd_functions=(_f_runner_precmd $precmd_functions)
`

var (
	outputStart = regexp.MustCompile(`\x1b\]133;C(?:;f=([A-Za-z0-9+/=]*))?\x07`)
	outputEnd   = regexp.MustCompile(`\x1b\]133;D;(\d+)\x07`)
)

func shellLog(l feature.Layout, name string) string {
	return filepath.Join(feature.RunnerDir(l, name), "shell.log")
}

// runnerShell replaces f with your zsh (your config, plus the marks above),
// recorded to shell.log: the runner tab's bottom pane.
func runnerShell(d deps, name string) error {
	dir := feature.RunnerDir(d.layout, name)
	zdot := filepath.Join(dir, "zdotdir")
	if err := os.MkdirAll(zdot, 0o755); err != nil {
		return err
	}
	files := map[string]string{
		".zshenv":   "[[ -r ~/.zshenv ]] && source ~/.zshenv\n",
		".zprofile": "[[ -r ~/.zprofile ]] && source ~/.zprofile\n",
		".zshrc":    runnerZshrc,
	}
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(zdot, f), []byte(body), 0o644); err != nil {
			return err
		}
	}
	bin, err := exec.LookPath("script")
	if err != nil {
		return err
	}
	if err := os.Chdir(feature.Dir(d.layout, name)); err != nil {
		return err
	}
	env := append(os.Environ(), "ZDOTDIR="+zdot)
	return syscall.Exec(bin, []string{"script", "-q", "-F", shellLog(d.layout, name), "zsh", "-il"}, env)
}

// runnerTab is the runner tab's list pane: the queued steps, each sent to the
// shell pane below with a key.
type runnerTab struct {
	ctx     context.Context
	d       deps
	name    string
	rules   guard.Rules
	shell   string // the shell pane
	cursor  int    // a step ID
	msg     string // the last action's result, under the list
	running *pending
	screen  *term.Screen
	batch   bool      // a: send the next open step when this one succeeds
	typed   time.Time // your last key to a running step
	scanned int64     // how far into shell.log your own commands were looked for
}

// pending is a step sent to the shell, its output not finished yet.
type pending struct {
	id     int
	offset int64 // where shell.log was when it was sent
	at     time.Time
	span   trace.Span // its own trace, from sent to its exit
}

func runRunnerTab(ctx context.Context, d deps, name string) error {
	pane, tab := os.Getenv("HERDR_PANE_ID"), os.Getenv("HERDR_TAB_ID")
	if pane == "" || !interactive() {
		return errors.New("f runner runs in a Herdr tab (cmd+ctrl+x)")
	}
	p, err := newGuardPaths()
	if err != nil {
		return err
	}
	rules, err := guard.LoadRules(p.rules)
	if err != nil {
		return err
	}
	t := &runnerTab{ctx: ctx, d: d, name: name, rules: rules}
	if t.shell, err = t.openShell(pane, tab); err != nil {
		return err
	}
	t.scanned = t.logSize()
	t.ctx = tracing.Detach(ctx) // open for weeks: each step is traced on its own
	// Taking mouse reports turns the wheel off; the list has no links to click.
	if t.screen, err = term.Open(true); err != nil {
		return err
	}
	defer t.screen.Close()
	keys := t.screen.Keys(ctx)
	tick := time.NewTicker(runnerPoll)
	defer tick.Stop()

	var seen time.Time
	draw := true
	for {
		if fi, err := os.Stat(feature.StepsPath(d.layout, name)); err == nil && !fi.ModTime().Equal(seen) {
			seen, draw = fi.ModTime(), true
		}
		if t.running == nil {
			t.noteOwn()
		} else if t.poll() {
			draw = true
		}
		s, err := feature.LoadSteps(d.layout, name)
		if err != nil {
			return err
		}
		t.fixCursor(s)
		if draw {
			rows, cols := term.Size()
			fmt.Print("\033[H\033[2J" + strings.ReplaceAll(t.render(s, rows, cols), "\n", "\r\n"))
			draw = false
		}
		select {
		case <-ctx.Done():
			return nil
		case key, ok := <-keys:
			if !ok || (key == "q" && !t.typing()) {
				return nil
			}
			if !t.typeToStep(key) {
				t.handle(key, s)
			}
			draw = true
		case <-tick.C:
		}
	}
}

// runnerPoll is how often the list looks for new steps and a running step's end.
const runnerPoll = 200 * time.Millisecond

// openShell finds the shell pane under this one: the runner shell it started
// before, else another pane in the tab (Herdr restores it as a bare shell), else
// a new one split off. A bare one gets the runner shell started in it.
func (t *runnerTab) openShell(pane, tab string) (string, error) {
	idFile := filepath.Join(feature.RunnerDir(t.d.layout, t.name), "pane")
	if raw, err := os.ReadFile(idFile); err == nil {
		if id := strings.TrimSpace(string(raw)); id != pane && herdr.PaneTab(t.ctx, t.d.run, id) == tab {
			return id, nil
		}
	}
	panes, err := herdr.TabPanes(t.ctx, t.d.run, os.Getenv("HERDR_WORKSPACE_ID"), tab)
	if err != nil {
		return "", err
	}
	id := ""
	for _, p := range panes {
		if p != pane {
			id = p
			break
		}
	}
	if id == "" {
		if id, err = herdr.SplitPane(t.ctx, t.d.run, pane, feature.Dir(t.d.layout, t.name), listShare); err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(filepath.Dir(idFile), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(idFile, []byte(id+"\n"), 0o644); err != nil {
		return "", err
	}
	return id, herdr.RunInPane(t.ctx, t.d.run, id, "exec f runner shell")
}

// fixCursor keeps the cursor on a step: the first open one when it has none.
func (t *runnerTab) fixCursor(s feature.Steps) {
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

func (t *runnerTab) move(s feature.Steps, by int) {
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
func (t *runnerTab) flag(cmd string) string {
	return guard.CheckCommand(cmd, t.rules).Reason
}

// typingGap is how long after your last key to a step the next one still counts
// as meant for it.
const typingGap = time.Second

// typing reports whether keys are for the step, not the list: it's running, or
// ended while you typed (the rest of a "yes⏎" mustn't skip or run the next one).
func (t *runnerTab) typing() bool {
	return t.running != nil || time.Since(t.typed) < typingGap
}

// typeToStep passes key to the running step, so you can answer its prompt
// without focusing the shell pane. False when the key is for the list.
func (t *runnerTab) typeToStep(key string) bool {
	if !t.typing() {
		return false
	}
	t.typed = time.Now()
	// Poll first: a key sent after the step ended would land on the shell's prompt.
	if t.running == nil || t.poll() {
		return true
	}
	if err := herdr.TypeInPane(t.ctx, t.d.run, t.shell, key); err != nil {
		t.msg = red(err.Error())
	}
	return true
}

func (t *runnerTab) handle(key string, s feature.Steps) {
	st := s.Get(t.cursor)
	t.msg = ""
	switch key {
	case "j", "\033[B":
		t.move(s, 1)
	case "k", "\033[A":
		t.move(s, -1)
	case "\r", "\n", "y":
		if st != nil {
			t.batch = false
			t.send(*st, key == "y")
		}
	case "a":
		if st != nil {
			t.batch = true
			t.send(*st, false)
		}
	case "s":
		if st != nil && st.Status.Open() {
			t.update(st.ID, func(st *feature.Step) { st.Status = feature.StepSkipped })
			t.note(fmt.Sprintf("f runner: the user skipped step %d: `%s`", st.ID, st.Cmd))
			t.move(s, 1)
		}
	case "e":
		if st != nil {
			t.edit(*st)
		}
	case "c":
		if st != nil {
			t.copy(*st)
		}
	}
}

// copy puts st's command on the clipboard.
func (t *runnerTab) copy(st feature.Step) {
	c := exec.CommandContext(t.ctx, "pbcopy")
	c.Stdin = strings.NewReader(st.Cmd)
	if err := c.Run(); err != nil {
		t.msg = red("copy: " + err.Error())
		return
	}
	t.msg = dim(fmt.Sprintf("copied step %d", st.ID))
}

// send types st into the shell pane, unless one is still running or the guard
// flags it (and it isn't forced with y).
func (t *runnerTab) send(st feature.Step, force bool) {
	if reason := t.flag(st.Cmd); reason != "" && !force {
		t.batch = false
		t.msg = red("guard: "+reason) + " · y runs it anyway"
		return
	}
	t.noteOwn() // before the step's own output lands in the recording
	offset := t.logSize()
	ctx, span := tracing.Unit(t.ctx, "f runner step", attribute.Int("step", st.ID))
	if err := herdr.RunInPane(ctx, t.d.run, t.shell, st.Cmd); err != nil {
		tracing.End(span, err)
		t.batch = false
		t.msg = red(err.Error())
		return
	}
	t.cursor = st.ID
	t.running = &pending{id: st.ID, offset: offset, at: time.Now(), span: span}
	t.msg = dim(fmt.Sprintf("step %d is running: keys go to it (ctrl+c stops it)", st.ID))
}

// poll finishes the running step once the shell marks its end: records the
// run, queues its result for the agent, and with a goes on to the next.
// Reports whether it finished.
func (t *runnerTab) poll() bool {
	p := t.running
	ran, done := nextRun(readFrom(shellLog(t.d.layout, t.name), p.offset))
	if !done {
		return false
	}
	out, exit := ran.out, ran.exit
	t.running = nil
	t.scanned = p.offset + int64(ran.end)
	var failed error
	if exit != 0 {
		failed = fmt.Errorf("exit %d", exit)
	}
	tracing.End(p.span, failed)
	l := t.d.layout
	run := feature.StepRun{Exit: exit, At: p.at, Log: feature.StepLogPath(l, t.name, p.id)}
	_ = os.WriteFile(run.Log, []byte(out), 0o644)
	var st feature.Step
	t.update(p.id, func(s *feature.Step) { s.Finish(run); st = *s })
	t.note(stepNote(st, run, out))
	status := green("exit 0")
	if exit != 0 {
		status = red(fmt.Sprintf("exit %d", exit))
	}
	t.msg = fmt.Sprintf("step %d: %s", p.id, status)
	if exit != 0 {
		t.batch = false
		return true
	}
	s, err := feature.LoadSteps(l, t.name)
	if err != nil {
		return true
	}
	t.cursor = 0
	t.fixCursor(s) // the next open step
	if next := s.Get(t.cursor); t.batch && next != nil && next.Status.Open() {
		t.send(*next, false)
	} else {
		t.batch = false
	}
	return true
}

// noteOwn tells the agent about the commands you typed in the shell yourself
// since the last look. One typed with a leading space stays private.
func (t *runnerTab) noteOwn() {
	size := t.logSize()
	if size < t.scanned { // a new shell started the recording over
		t.scanned = 0
	}
	if size == t.scanned {
		return
	}
	log := shellLog(t.d.layout, t.name)
	rec := readFrom(log, t.scanned)
	for {
		run, done := nextRun(rec)
		if !done {
			return
		}
		rec = rec[run.end:]
		t.scanned += int64(run.end)
		if run.cmd != "" && !strings.HasPrefix(run.cmd, " ") {
			t.note(ownNote(run, log))
		}
	}
}

func (t *runnerTab) logSize() int64 {
	fi, err := os.Stat(shellLog(t.d.layout, t.name))
	if err != nil {
		return 0
	}
	return fi.Size()
}

// shellRun is one finished command in the shell recording.
type shellRun struct {
	cmd  string // as typed; "" from a shell started before the marks had it
	out  string
	exit int
	end  int // where its end mark ends in the recording
}

// nextRun finds the first finished command in the shell recording: its output
// is between the first start mark and the end mark after it.
func nextRun(rec string) (shellRun, bool) {
	start := outputStart.FindStringSubmatchIndex(rec)
	if start == nil {
		return shellRun{}, false
	}
	rest := rec[start[1]:]
	end := outputEnd.FindStringSubmatchIndex(rest)
	if end == nil {
		return shellRun{}, false
	}
	run := shellRun{out: rest[:end[0]], end: start[1] + end[1]}
	run.exit, _ = strconv.Atoi(rest[end[2]:end[3]])
	if start[2] >= 0 {
		cmd, _ := base64.StdEncoding.DecodeString(rec[start[2]:start[3]])
		run.cmd = string(cmd)
	}
	return run, true
}

func readFrom(path string, offset int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return ""
	}
	b, _ := io.ReadAll(f)
	return string(b)
}

// edit opens st's command in $EDITOR; the agent sees the original next to yours.
func (t *runnerTab) edit(st feature.Step) {
	file := filepath.Join(feature.RunnerDir(t.d.layout, t.name), fmt.Sprintf("edit-%d.sh", st.ID))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.msg = red(err.Error())
		return
	}
	defer os.Remove(file)
	if err := os.WriteFile(file, []byte(st.Cmd+"\n"), 0o644); err != nil {
		t.msg = red(err.Error())
		return
	}
	editor := cmp.Or(os.Getenv("VISUAL"), os.Getenv("EDITOR"), "nvim")
	resume := t.screen.Suspend()
	c := exec.Command("sh", "-c", editor+` "$1"`, "editor", file)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := c.Run()
	resume()
	if err != nil {
		t.msg = red("edit: " + err.Error())
		return
	}
	raw, err := os.ReadFile(file)
	if cmd := strings.TrimSpace(string(raw)); err == nil && cmd != "" {
		t.update(st.ID, func(s *feature.Step) { s.Edit(cmd) })
	}
}

func (t *runnerTab) update(id int, fn func(*feature.Step)) {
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

func (t *runnerTab) note(n string) {
	if err := feature.AddSyncNotes(t.d.layout, t.name, n); err != nil {
		t.msg = red("note for the agent: " + err.Error())
	}
}

// runnerKeys are the list's keys, shown beside it (or under it in a narrow pane).
var runnerKeys = [][2]string{{"⏎", "run"}, {"a", "run remaining"}, {"s", "skip"}, {"e", "edit"}, {"c", "copy"}, {"j/k", "move"}, {"q", "quit"}}

// Below this width the list takes the whole pane: details under the cursor's
// step, keys on one line at the bottom.
const sideMinCols = 70

// render draws the list to fit the pane, scrolled to keep the cursor in view.
// Each step is one line, its command cut to fit, except the cursor's: whole,
// wrapped. In a wide pane a column on the right has its why, your edit, and
// the guard's warning, then the keys.
func (t *runnerTab) render(s feature.Steps, rows, cols int) string {
	if cols < sideMinCols {
		return t.renderNarrow(s, rows, cols)
	}
	width := cols * 3 / 5 // the list's; the rest is " │ " and the details
	side := cols - width - 3
	lines, at, pos := t.listLines(s, width, false)
	var below []string
	if t.msg != "" {
		below = append(below, t.msg)
	}
	if rows == 0 {
		rows = 2 + len(lines) + len(below)
	}
	lines = scroll(lines, at, rows-2-len(below))
	left := append([]string{t.head(len(s.List), pos, width), ""}, append(lines, below...)...)

	var right []string
	if st := s.Get(t.cursor); st != nil {
		right = t.details(*st, side)
	}
	var keys []string
	for _, k := range runnerKeys {
		keys = append(keys, fmt.Sprintf("%-4s %s", k[0], dim(k[1])))
	}
	if gap := rows - len(right) - len(keys); gap > 0 {
		right = append(right, make([]string, gap)...)
	}
	right = append(right, keys...)

	out := make([]string, rows)
	for i := range out {
		var l, r string
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		out[i] = padRight(l, width) + dim(" │ ") + r
	}
	// No newline after the last line: on the pane's bottom row it would scroll the header away.
	return strings.Join(out, "\n")
}

// renderNarrow is the list alone: the cursor's details under its step.
func (t *runnerTab) renderNarrow(s feature.Steps, rows, cols int) string {
	lines, at, pos := t.listLines(s, cols, true)
	var parts []string
	for _, k := range runnerKeys {
		parts = append(parts, k[0]+": "+k[1])
	}
	below := []string{dim(clip(strings.Join(parts, " · "), cols-1))}
	if t.msg != "" {
		below = append([]string{t.msg}, below...)
	}
	lines = scroll(lines, at, rows-2-len(below))
	return t.head(len(s.List), pos, cols) + "\n\n" + strings.Join(append(lines, below...), "\n")
}

// head is the title, with the cursor's place (3/20) at the right edge.
func (t *runnerTab) head(total, pos, width int) string {
	head := bold(t.name) + " " + dim("· runner")
	if pos == 0 {
		return head
	}
	n := fmt.Sprintf("%d/%d", pos, total)
	return padRight(head, width-1-len(n)) + dim(n)
}

// listLines is a line per step, cut to width, but the cursor's command whole
// (wrapped); with details, its why, edit, and guard warning under it. Returns
// the cursor's lines and its place among the steps (1-based; 0 with none).
func (t *runnerTab) listLines(s feature.Steps, width int, details bool) (lines []string, at cursorLines, pos int) {
	for i, st := range s.List {
		pointer := "  "
		if st.ID == t.cursor {
			pointer, at.first, pos = bold("› "), len(lines), i+1
		}
		mark, result := dim("·"), ""
		switch {
		case t.running != nil && t.running.id == st.ID:
			mark, result = bold("▶"), "  "+dim("running")
		case st.Status == feature.StepDone:
			mark = green("✓")
		case st.Status == feature.StepFailed:
			mark, result = red("✗"), "  "+red(fmt.Sprintf("exit %d", st.Run.Exit))
		case st.Status == feature.StepSkipped:
			mark, result = dim("–"), "  "+dim("skipped")
		}
		if st.ID != t.cursor {
			lines = append(lines, fmt.Sprintf("%s%s %3d  %s%s", pointer, mark, st.ID, clip(st.Cmd, cmdWidth(width)), result))
			continue
		}
		indent := strings.Repeat(" ", 9)
		for j, l := range wrap(st.Cmd, cmdWidth(width)) {
			if j == 0 {
				lines = append(lines, fmt.Sprintf("%s%s %3d  %s%s", pointer, mark, st.ID, l, result))
			} else {
				lines = append(lines, indent+l)
			}
		}
		if details {
			for _, d := range t.details(st, width-9) {
				lines = append(lines, indent+d)
			}
		}
		at.last = len(lines) - 1
	}
	if len(lines) == 0 {
		lines = append(lines, dim(clip("No steps. The agent queues them with f runner add.", width)))
	}
	return lines, at, pos
}

// details are st's why, your edit, and the guard's warning, wrapped to width.
func (t *runnerTab) details(st feature.Step, width int) []string {
	var out []string
	add := func(text string, style func(string) string) {
		if len(out) > 0 {
			out = append(out, "")
		}
		for _, l := range wrap(text, width) {
			out = append(out, style(l))
		}
	}
	if st.Why != "" {
		add(st.Why, func(s string) string { return s })
	}
	if st.EditedFrom != "" {
		add("edited from: "+st.EditedFrom, dim)
	}
	if reason := t.flag(st.Cmd); reason != "" {
		add("guard: "+reason, red)
	}
	return out
}

// cmdWidth is how much of a command fits on a list line of width: the rest
// holds the pointer, mark, ID, and a result like "exit 127".
func cmdWidth(width int) int { return width - 20 }

// cursorLines are the list lines of the cursor's step.
type cursorLines struct{ first, last int }

// scroll keeps room lines of lines, with the cursor's step in the middle (its
// top, if it's taller than room).
func scroll(lines []string, at cursorLines, room int) []string {
	if room <= 0 || len(lines) <= room {
		return lines
	}
	first := at.first - max(room-(at.last-at.first+1), 0)/2
	first = min(max(first, 0), len(lines)-room, at.first)
	return lines[first : first+room]
}

// wrap breaks s into lines of at most width runes, at spaces where it can.
func wrap(s string, width int) []string {
	if width < 10 {
		return []string{s}
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, w := range strings.Fields(para) {
			for len([]rune(w)) > width { // a word longer than a line
				if line != "" {
					out, line = append(out, line), ""
				}
				out, w = append(out, string([]rune(w)[:width])), string([]rune(w)[width:])
			}
			switch {
			case line == "":
				line = w
			case len([]rune(line))+1+len([]rune(w)) <= width:
				line += " " + w
			default:
				out, line = append(out, line), w
			}
		}
		out = append(out, line)
	}
	return out
}

// padRight pads s (which may hold color codes) with spaces to n columns.
func padRight(s string, n int) string {
	w := len([]rune(ansiEscape.ReplaceAllString(s, "")))
	return s + strings.Repeat(" ", max(n-w, 1))
}

// clip fits s on one line of n columns (no limit if n is unknown).
func clip(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ⏎ ")
	if r := []rune(s); n > 1 && len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// stepNote is what the agent reads about a run, with the user's next prompt.
func stepNote(st feature.Step, run feature.StepRun, out string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "f runner: the user ran step %d: exit %d.\n", st.ID, run.Exit)
	if st.EditedFrom != "" {
		fmt.Fprintf(&b, "They edited it first; you queued: `%s`\n", st.EditedFrom)
	}
	fmt.Fprintf(&b, "$ %s\n```\n%s\n```\nFull output: %s", st.Cmd, logTail(out, stepNoteLines, stepNoteBytes), run.Log)
	return b.String()
}

// altScreen is what full-screen programs (vim, less) switch to: their output is
// redraws, not text.
const altScreen = "\x1b[?1049h"

// ownNote is what the agent reads about a command you typed in the shell.
func ownNote(run shellRun, log string) string {
	out := "(full-screen program, output left out)"
	if !strings.Contains(run.out, altScreen) {
		out = logTail(run.out, ownNoteLines, ownNoteBytes)
	}
	return fmt.Sprintf("f runner: the user ran their own command in the runner's shell (not a queued step): exit %d.\n$ %s\n```\n%s\n```\nWhole recording: %s", run.exit, run.cmd, out, log)
}

// promptSP is zsh's mark for output without a final newline (PROMPT_SP), drawn
// before the next prompt whether or not it's needed.
var promptSP = regexp.MustCompile(`(\x1b\[[0-9;]*m)*[%#](\x1b\[[0-9;]*m)* *\r \r\s*$`)

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[()][0-9A-Za-z]|\x1b[=>]`)

// logTail is the last lines of terminal output as plain text: no colors, and
// a line redrawn with \r (progress bars) as it ended up.
func logTail(log string, lines, max int) string {
	log = ansiEscape.ReplaceAllString(promptSP.ReplaceAllString(log, ""), "")
	out := strings.Split(strings.TrimSpace(log), "\n")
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
	if strings.TrimSpace(text) == "" {
		return "(no output)"
	}
	return text
}
