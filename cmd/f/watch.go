package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/model"
	"github.com/seanturner026/f/internal/term"
	"github.com/seanturner026/f/internal/tracing"
)

// The PRs tab (`f prs --watch`) shows each repo's PRs and their checks, and
// keeps .context/state.json fresh for the picker. It only asks GitHub while
// there's something to wait for:
//
//   - checks running: every pollEvery
//   - just pushed or a new PR: every pollEvery for settleFor (checks take a
//     moment to show up on a new commit)
//   - otherwise: no GitHub calls; every tick it only looks for a push (the
//     remote-tracking refs in each worktree) or a state.json change (the agent
//     recorded or refreshed PRs)
//
// r refreshes now (re-runs, merges) and syncs repos whose PR merged; f sends failing checks to the agent (f ci fix);
// q quits.
const (
	watchTick = 5 * time.Second
	pollEvery = 60 * time.Second
	settleFor = 5 * time.Minute
)

// watchMode is what the watcher is waiting for.
type watchMode string

const (
	modeIdle     watchMode = "waiting for a push"
	modeRunning  watchMode = "checks running: refreshing every minute"
	modeSettling watchMode = "just pushed: refreshing every minute"
)

func currentMode(prs []model.PR, now, settleUntil time.Time) watchMode {
	if checksRunning(prs) {
		return modeRunning
	}
	if now.Before(settleUntil) {
		return modeSettling
	}
	return modeIdle
}

// checksRunning reports whether an active PR has a check still running (even
// if another already failed: its result is still to come).
func checksRunning(prs []model.PR) bool {
	for _, p := range prs {
		if p.Status.IsActive() && slices.ContainsFunc(p.Checks, func(c model.Check) bool { return c.State == model.CheckPending }) {
			return true
		}
	}
	return false
}

// shouldPoll reports whether it's time to ask GitHub again.
func shouldPoll(prs []model.PR, now, lastPoll, settleUntil time.Time) bool {
	return currentMode(prs, now, settleUntil) != modeIdle && now.Sub(lastPoll) >= pollEvery
}

// watchedRefs lists the remote-tracking refs whose moves mean a push: the
// feature branch in every repo, plus each active PR's head (gh stacks).
func watchedRefs(name string, repos []string, prs []model.PR) map[string][]string {
	refs := map[string][]string{}
	for _, repo := range repos {
		refs[repo] = []string{"refs/remotes/origin/" + name}
	}
	for _, p := range prs {
		ref := "refs/remotes/origin/" + p.Head
		if p.Status.IsActive() && p.Head != "" && !slices.Contains(refs[p.Repo], ref) {
			refs[p.Repo] = append(refs[p.Repo], ref)
		}
	}
	return refs
}

// remoteHeads resolves the watched refs ("" if a ref doesn't exist yet).
func remoteHeads(ctx context.Context, d deps, name string, repos []string, prs []model.PR) map[string]string {
	heads := map[string]string{}
	run := d.untraced() // every tick for as long as the tab is open: spans would pile up in one trace
	for repo, refs := range watchedRefs(name, repos, prs) {
		wt := feature.RepoDir(d.layout, name, repo)
		for _, ref := range refs {
			sha, _ := run.Run(ctx, wt, "git", "rev-parse", "-q", "--verify", ref)
			heads[repo+" "+ref] = sha
		}
	}
	return heads
}

// pushed reports whether a ref watched before moved, including from "" (first
// push of a branch). Refs that are newly watched don't count.
func pushed(before, after map[string]string) bool {
	for k, v := range after {
		if old, ok := before[k]; ok && old != v {
			return true
		}
	}
	return false
}

func watchPRs(ctx context.Context, d deps, name string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	screen, err := term.Open(false) // no mouse reports: PR and check links stay clickable
	if err != nil {
		return err
	}
	defer screen.Close()
	keys := screen.Keys(ctx)

	repos, _ := feature.Repos(d.layout, name)
	state, _ := feature.LoadState(d.layout, name)
	self, _ := os.Executable()
	built := modTime(self)
	var (
		errs        map[string]error
		lastPoll    time.Time
		settleUntil time.Time
		note        string
		stateMod    = modTime(feature.StatePath(d.layout, name))
		heads       = remoteHeads(ctx, d, name, repos, state.PRs)
	)
	ctx = tracing.Detach(ctx) // open for weeks: each refresh and key is traced on its own
	refresh := func() {
		draw(watchView{name: name, repos: repos, state: state, errs: errs, mode: currentMode(state.PRs, time.Now(), settleUntil), note: "refreshing…"})
		ctx, span := tracing.Unit(ctx, "f prs refresh")
		s, e, err := feature.RefreshPRs(ctx, d.run, d.layout, name)
		tracing.End(span, err)
		lastPoll, errs, note = time.Now(), e, ""
		if err != nil {
			note = red(err.Error())
			return
		}
		state, stateMod = s, modTime(feature.StatePath(d.layout, name))
	}
	refresh()

	tick := time.NewTicker(watchTick)
	defer tick.Stop()
	for {
		now := time.Now()
		draw(watchView{name: name, repos: repos, state: state, errs: errs, mode: currentMode(state.PRs, now, settleUntil), note: note, now: now})
		select {
		case <-ctx.Done():
			return nil
		case k, ok := <-keys:
			switch {
			case !ok || k == "q":
				return nil
			case k == "r":
				refresh()
				ctx, span := tracing.Unit(ctx, "f prs sync")
				var err error
				if !piWorking(ctx, d, name) { // a merge? bring its repo back onto main
					var lines []string
					if lines, err = reconcileLines(ctx, d, name, false); err == nil && len(lines) > 0 {
						note = strings.Join(lines, "\n")
					}
					state, _ = feature.LoadState(d.layout, name)
					stateMod = modTime(feature.StatePath(d.layout, name))
				}
				tracing.End(span, err)
			case k == "f":
				note = "sending failing checks to the agent…"
				draw(watchView{name: name, repos: repos, state: state, errs: errs, mode: currentMode(state.PRs, time.Now(), settleUntil), note: note})
				ctx, span := tracing.Unit(ctx, "f ci fix")
				n, err := sendCIFix(ctx, d, name)
				tracing.End(span, err)
				state, _ = feature.LoadState(d.layout, name) // sendCIFix refreshed it
				stateMod, lastPoll = modTime(feature.StatePath(d.layout, name)), time.Now()
				switch {
				case err != nil:
					note = red(err.Error())
				case n == 0:
					note = "no failing checks"
				default:
					note = green(fmt.Sprintf("sent %d failing check(s) to the agent: it fixes and pushes", n))
				}
			}
			continue
		case <-tick.C:
		}

		// A new f was installed: run it, so old code doesn't keep saving state.
		if m := modTime(self); !built.IsZero() && !m.IsZero() && !m.Equal(built) {
			screen.Close()
			tracing.Finish(ctx)
			return syscall.Exec(self, os.Args, os.Environ())
		}

		// Someone else (the agent) updated the state: take it; a new PR settles like a push.
		if m := modTime(feature.StatePath(d.layout, name)); !m.Equal(stateMod) {
			before := len(state.PRs)
			if s, err := feature.LoadState(d.layout, name); err == nil {
				state, stateMod = s, m
			}
			if len(state.PRs) > before {
				settleUntil, lastPoll = time.Now().Add(settleFor), time.Time{}
			}
		}
		if r, err := feature.Repos(d.layout, name); err == nil {
			repos = r // f add may have added one
		}
		after := remoteHeads(ctx, d, name, repos, state.PRs)
		if pushed(heads, after) {
			settleUntil, lastPoll = time.Now().Add(settleFor), time.Time{}
		}
		heads = after
		if shouldPoll(state.PRs, time.Now(), lastPoll, settleUntil) {
			refresh()
		}
	}
}

func modTime(path string) time.Time {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

func draw(v watchView) {
	if v.now.IsZero() {
		v.now = time.Now()
	}
	rows, _ := term.Size()
	fmt.Print("\033[H\033[2J" + fit(renderWatch(v), rows))
}

// fit cuts text to rows lines, saying how many didn't fit: the alternate screen
// has no scrollback to find them in (rows 0: unknown, no cut).
func fit(text string, rows int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if rows <= 0 || len(lines) <= rows {
		return strings.Join(lines, "\n")
	}
	cut := lines[:rows-1]
	return strings.Join(cut, "\n") + "\n" + dim(fmt.Sprintf("… %d more lines: make this pane taller", len(lines)-len(cut)))
}

type watchView struct {
	name  string
	repos []string
	state feature.State
	errs  map[string]error
	mode  watchMode
	note  string // replaces the mode line (e.g. "refreshing…", an error)
	now   time.Time
}

var checkMark = map[model.CheckState]string{
	model.CheckFail:    red("✗"),
	model.CheckPending: color("36", "⋯"),
	model.CheckPass:    green("✓"),
	model.CheckSkipped: dim("–"),
}

// renderWatch draws the PRs tab: per repo its PRs, and for open ones the
// failing and running checks one per line, passed/skipped as a count.
// PRs and checks are hyperlinks to GitHub and CI.
func renderWatch(v watchView) string {
	var b strings.Builder
	status := dim(string(v.mode))
	if v.note != "" {
		status = v.note
	}
	ago := "never"
	if !v.state.PRsRefreshedAt.IsZero() {
		ago = v.now.Sub(v.state.PRsRefreshedAt).Round(time.Second).String() + " ago"
	}
	fmt.Fprintf(&b, "%s %s\n%s %s\n\n", bold(v.name), dim("· PRs · updated "+ago), status, dim("· r refresh · f fix CI · q quit"))

	byRepo := map[string][]model.PR{}
	for _, p := range v.state.PRs {
		byRepo[p.Repo] = append(byRepo[p.Repo], p)
	}
	for _, repo := range v.repos {
		fmt.Fprintln(&b, bold(repo))
		if err := v.errs[repo]; err != nil {
			fmt.Fprintf(&b, "  %s\n", red("gh: "+err.Error()))
		}
		if len(byRepo[repo]) == 0 {
			fmt.Fprintln(&b, dim("  no PR"))
		}
		// Merged/closed PRs: one dim line per status; open ones in full.
		var done = map[model.PRStatus][]string{}
		for _, p := range byRepo[repo] {
			if !p.Status.IsActive() {
				done[p.Status] = append(done[p.Status], link(p.URL, fmt.Sprintf("#%d", p.Number)))
			}
		}
		for _, st := range []model.PRStatus{model.PRStatusMerged, model.PRStatusClosed} {
			if len(done[st]) > 0 {
				fmt.Fprintf(&b, "  %s\n", dim(fmt.Sprintf("%s: %s", st, strings.Join(done[st], " "))))
			}
		}
		for i, p := range byRepo[repo] {
			prefix := model.StackPrefix(byRepo[repo], i)
			if !p.Status.IsActive() {
				continue
			}
			fmt.Fprintf(&b, "  %s%s %s  %s\n", prefix, link(p.URL, fmt.Sprintf("#%d", p.Number)), p.Status, link(p.URL, p.Title))
			indent := "    " + strings.Repeat(" ", len([]rune(prefix)))
			b.WriteString(renderChecks(indent, p.Checks))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func renderChecks(indent string, checks []model.Check) string {
	if len(checks) == 0 {
		return indent + dim("no checks yet") + "\n"
	}
	var b strings.Builder
	counts := map[model.CheckState]int{}
	for _, state := range []model.CheckState{model.CheckFail, model.CheckPending} {
		for _, c := range checks {
			if c.State == state {
				fmt.Fprintf(&b, "%s%s %s\n", indent, checkMark[state], link(c.URL, c.Name))
			}
		}
	}
	for _, c := range checks {
		counts[c.State]++
	}
	var done []string
	if n := counts[model.CheckPass]; n > 0 {
		done = append(done, fmt.Sprintf("%d passed", n))
	}
	if n := counts[model.CheckSkipped]; n > 0 {
		done = append(done, fmt.Sprintf("%d skipped", n))
	}
	if len(done) > 0 {
		mark := checkMark[model.CheckPass]
		if counts[model.CheckPass] == 0 {
			mark = checkMark[model.CheckSkipped]
		}
		fmt.Fprintf(&b, "%s%s %s\n", indent, mark, dim(strings.Join(done, " · ")))
	}
	return b.String()
}
