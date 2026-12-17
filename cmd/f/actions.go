package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/seanturner026/f/internal/agent"
	"github.com/seanturner026/f/internal/beads"
	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/herdr"
	"github.com/seanturner026/f/internal/model"
	"github.com/seanturner026/f/internal/shell"
	"github.com/seanturner026/f/internal/tracing"
)

// deps are what the actions need: where features live and how to run commands.
type deps struct {
	layout  feature.Layout
	run     feature.Runner
	socket  herdr.Caller
	noHerdr bool
}

func newDeps() (deps, error) {
	l, err := feature.DefaultLayout()
	if err != nil {
		return deps{}, err
	}
	return deps{layout: l, run: tracing.Traced{Runner: shell.Exec{}, Base: l.Base}, socket: herdr.DefaultSocket(), noHerdr: os.Getenv("F_NO_HERDR") != ""}, nil
}

// untraced is d.run without spans, for polls that run every few seconds.
func (d deps) untraced() feature.Runner {
	if t, ok := d.run.(tracing.Traced); ok {
		return t.Runner
	}
	return d.run
}

func checkName(name string) error {
	// The CLI routes other subcommand names before start; the hidden help command doesn't.
	if name == "help" {
		return fmt.Errorf("%q is a subcommand; pick another name", name)
	}
	return feature.CheckName(name)
}

func resolve(d deps, explicit string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	name, err := feature.Resolve(d.layout, explicit, cwd)
	if err != nil {
		return "", err
	}
	return name, nil
}

// goal prints the feature's goal, or sets it (regenerating AGENTS.md).
func goal(ctx context.Context, d deps, explicit, text string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	if text == "" {
		info, err := feature.LoadInfo(d.layout, name)
		if err != nil {
			return err
		}
		if info.Goal == "" {
			info.Goal = dim("(not set)")
		}
		fmt.Println(info.Goal)
		return nil
	}
	info, err := feature.Sync(d.layout, name, text)
	if err != nil {
		return err
	}
	if info.Issue != "" {
		return beads.SetDescription(ctx, d.run, d.layout.Base, info.Issue, text)
	}
	return nil
}

// start creates a feature, or reopens it if it exists. With no name, it picks
// an existing feature to reopen.
func start(ctx context.Context, d deps, name string, repos []string) error {
	if name == "" {
		if len(feature.List(d.layout)) == 0 {
			fmt.Print(rootHelp(newApp(d)))
			return nil
		}
		tracing.Rename(ctx, "f picker")
		picked, create, err := pickFeature(ctx, d)
		if err != nil || picked == "" {
			return err
		}
		if create {
			return start(ctx, d, picked, nil)
		}
		return reopen(ctx, d, picked)
	}
	if err := checkName(name); err != nil {
		return err
	}
	if feature.Exists(d.layout, name) {
		tracing.Rename(ctx, "f open")
		return reopen(ctx, d, name)
	}

	if _, ok := feature.InTrash(d.layout, name); ok {
		return fmt.Errorf("%q: %w (its branch too): f restore %s, or pick another name", name, feature.ErrInTrash, name)
	}

	tracing.Rename(ctx, "f start")
	if len(repos) == 0 && !interactive() {
		// fzf would wait forever for a terminal that isn't there (the agent's /f).
		return fmt.Errorf("new feature %q needs repos: f %s -r <repo> [-r <repo>...], or /f %s in chat (it asks)", name, name, name)
	}
	if len(repos) == 0 {
		all, err := feature.BaseRepos(d.layout)
		if err != nil {
			return err
		}
		if repos, err = pickRepos(all, nil); err != nil {
			return err
		}
	}
	if len(repos) == 0 {
		return errors.New("no repos selected; aborted")
	}
	if err := feature.CheckRepos(d.layout, repos); err != nil {
		return err
	}

	fmt.Println(bold(name))
	if !d.noHerdr && herdr.Inside() {
		// Open the workspace now; worktrees and the beads issue come in the
		// background (fetching takes seconds) while you write the first prompt.
		if err := setupInBackground(ctx, d, name, repos); err != nil {
			return err
		}
		return launch(ctx, d, name, false)
	}
	if err := addRepos(ctx, d, name, repos); err != nil {
		return err
	}
	if _, err := feature.Sync(d.layout, name, ""); err != nil {
		return err
	}
	ensureIssue(ctx, d, name)
	return launch(ctx, d, name, false)
}

// setupInBackground records repos as pending (so AGENTS.md, nvim and the agent know
// them already) and starts `f setup` to add their worktrees.
func setupInBackground(ctx context.Context, d deps, name string, repos []string) error {
	if err := feature.BeginSetup(d.layout, name, repos); err != nil {
		return err
	}
	if _, err := feature.Sync(d.layout, name, ""); err != nil {
		return err
	}
	startDetached(ctx, append([]string{"setup", "-f", name}, repos...)...)
	return nil
}

// setup is `f setup`: add repos' worktrees (concurrently), then the beads
// issue, and tell the agent what's ready (or failed) with its next prompt. It waits
// for it before a run (state.json "setup").
func setup(ctx context.Context, d deps, name string, repos []string) error {
	added := addWorktrees(ctx, d, name, repos, func(a *addedRepo) {
		if a.err == nil {
			_, a.err = feature.Sync(d.layout, name, "") // its instructions file, for AGENTS.md
		}
		_ = feature.FinishSetup(d.layout, name, a.repo) // progress for the agent's "setting up (n/m)"
	})
	var ready, notes []string
	for _, a := range added {
		if a.err != nil {
			notes = append(notes, fmt.Sprintf("couldn't set up %s: %v (retry: f add %s)", a.repo, a.err, a.repo))
			continue
		}
		if file := feature.InstructionFile(d.layout, name, a.repo); file != "" {
			ready = append(ready, fmt.Sprintf("%s/ (instructions: %s)", a.repo, file))
		} else {
			ready = append(ready, a.repo+"/")
		}
	}
	if len(ready) > 0 {
		notes = append([]string{"worktrees ready (AGENTS.md lists them): " + strings.Join(ready, ", ")}, notes...)
	}
	// Notes first, then end setup: the agent stops waiting when setup ends and takes
	// the notes right after.
	err := feature.AddSyncNotes(d.layout, name, notes...)
	if endErr := feature.EndSetup(d.layout, name); err == nil {
		err = endErr
	}
	if _, syncErr := feature.Sync(d.layout, name, ""); err == nil { // drop failed repos from feature.json
		err = syncErr
	}
	ensureIssue(ctx, d, name) // bd create: ~0.8s, after the agent is unblocked
	return err
}

// setupWait blocks until f setup has added the current feature's worktrees
// (state.json "setup" cleared): the Claude Code mod holds a turn on it. A
// crashed f setup must not block the agent forever, hence the timeout.
func setupWait(ctx context.Context, d deps) error {
	const timeout = 5 * time.Minute
	name, err := resolve(d, "")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if state, err := feature.LoadState(d.layout, name); err != nil || state.Setup == nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("setup still running after %s", timeout)
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// addRepos adds repos' worktrees right away, saying how each went.
func addRepos(ctx context.Context, d deps, name string, repos []string) error {
	info("  fetching %s", strings.Join(repos, ", "))
	var errs []error
	for _, a := range addWorktrees(ctx, d, name, repos, nil) {
		switch a.result {
		case feature.AddedNewBranch:
			ok("  %s: worktree on new branch %s (from %s)", a.repo, name, a.base)
		case feature.AddedExistingBranch:
			ok("  %s: worktree on existing branch %s", a.repo, name)
		case feature.AlreadyPresent:
			info("  %s: already present", a.repo)
		}
		if a.err != nil {
			errs = append(errs, a.err)
		}
	}
	return errors.Join(errs...)
}

// addedRepo is how adding one repo's worktree went.
type addedRepo struct {
	repo   string
	result feature.AddResult
	base   string // what a new branch started from
	err    error
}

// addWorktrees adds repos' worktrees all at once (independent clones: their
// fetches overlap). done, if set, runs as each one finishes, one at a time.
func addWorktrees(ctx context.Context, d deps, name string, repos []string, done func(*addedRepo)) []addedRepo {
	out := make([]addedRepo, len(repos))
	var wg sync.WaitGroup
	var one sync.Mutex
	for i, repo := range repos {
		wg.Go(func() {
			a := &out[i]
			a.repo = repo
			a.result, a.base, a.err = feature.AddRepo(ctx, d.run, d.layout, name, repo)
			if done != nil {
				one.Lock()
				done(a)
				one.Unlock()
			}
		})
	}
	wg.Wait()
	return out
}

// addRunnerTab gives the feature's open workspace a runner tab if it predates them.
func addRunnerTab(ctx context.Context, d deps, name string) error {
	ws, err := herdr.FindWorkspace(ctx, d.run, name)
	if err != nil || ws == "" {
		return err
	}
	_, err = herdr.AddRunnerTab(ctx, d.run, d.socket, ws, feature.Dir(d.layout, name))
	return err
}

// featureRepos is the feature's repos for its Herdr tabs: feature.json's list,
// which has repos f setup is still adding (their review tabs wait for them).
func featureRepos(d deps, name string) ([]string, error) {
	if info, err := feature.LoadInfo(d.layout, name); err == nil && len(info.Repos) > 0 {
		return info.Repos, nil
	}
	return feature.Repos(d.layout, name)
}

// reopen opens an existing feature (resuming its agent if it was asleep),
// then puts the least recently opened idle agents beyond maxLiveAgents to sleep.
// Its feature.json and AGENTS.md are rewritten first (keeping the goal), so
// template and repo changes reach it.
func reopen(ctx context.Context, d deps, name string) error {
	_, _ = feature.SetFlagged(d.layout, name, false, false)
	if _, err := feature.Sync(d.layout, name, ""); err != nil {
		return err
	}
	ensureIssue(ctx, d, name)
	syncInBackground(ctx, name)
	_ = feature.MarkOpened(d.layout, name)
	if err := launch(ctx, d, name, true); err != nil {
		return err
	}
	if !d.noHerdr && herdr.Inside() {
		sleepOldAgents(ctx, d, name)
	}
	return nil
}

// launch runs the agent for the feature: in its own Herdr workspace when
// called from inside Herdr, otherwise right here in this terminal.
func launch(ctx context.Context, d deps, name string, reopen bool) error {
	dir := feature.Dir(d.layout, name)
	chat := agent.For(name, dir, reopen)
	// Inside Herdr, its server is up by definition: skip the status round trip.
	if !d.noHerdr && herdr.Inside() {
		repos, err := featureRepos(d, name)
		if err != nil {
			return err
		}
		_ = herdr.BackToChat(ctx, d.run)
		result, err := herdr.OpenWorkspace(ctx, d.run, name, dir, repos, chat)
		if err != nil {
			return err
		}
		if result != herdr.OpenCreated {
			if err := addRunnerTab(ctx, d, name); err != nil {
				return err
			}
		}
		ok("%s herdr workspace %s", result, name)
		return nil
	}
	if !interactive() {
		fmt.Printf("cd %s && %s %s\n", shell.Quote(dir), chat.Bin, strings.Join(shell.QuoteAll(chat.Args), " "))
		return nil
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	bin, err := exec.LookPath(chat.Bin)
	if err != nil {
		return err
	}
	tracing.Finish(ctx) // Exec replaces this process: write the spans first
	return syscall.Exec(bin, append([]string{chat.Bin}, chat.Args...), os.Environ())
}

// resume restarts the agent, nvim, review, and prs in every open feature workspace
// where they stopped (after a Herdr restart its layout is back, bare shells).
func resume(ctx context.Context, d deps) error {
	if d.noHerdr || !(herdr.Inside() || herdr.Available(ctx, d.run)) {
		return herdr.ErrUnavailable
	}
	open, err := herdr.FeatureWorkspaces(ctx, d.run, feature.List(d.layout))
	if err != nil {
		return err
	}
	if len(open) == 0 {
		info("no feature workspaces open")
		return nil
	}
	type result struct {
		n   int
		err error
	}
	// The agent takes a few seconds to start: do the workspaces concurrently.
	results := map[string]*result{}
	var wg sync.WaitGroup
	for name, ws := range open {
		res := &result{}
		results[name] = res
		wg.Add(1)
		go func() {
			defer wg.Done()
			repos, err := featureRepos(d, name)
			if err != nil {
				res.err = err
				return
			}
			res.n, res.err = herdr.ReviveWorkspace(ctx, d.run, ws, name, repos, agent.For(name, feature.Dir(d.layout, name), true))
			if res.err == nil {
				var added bool
				if added, res.err = herdr.AddRunnerTab(ctx, d.run, d.socket, ws, feature.Dir(d.layout, name)); added {
					res.n++
				}
			}
		}()
	}
	wg.Wait()
	names := make([]string, 0, len(results))
	for name := range results {
		names = append(names, name)
	}
	sort.Strings(names)
	var errs []error
	for _, name := range names {
		switch res := results[name]; {
		case res.err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", name, res.err))
		case res.n > 0:
			ok("%s: restarted %d tab(s)", name, res.n)
		default:
			info("%s: already running", name)
		}
	}
	return errors.Join(errs...)
}

func add(ctx context.Context, d deps, explicit string, repos []string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	if len(repos) == 0 {
		have, err := feature.Repos(d.layout, name)
		if err != nil {
			return err
		}
		all, err := feature.BaseRepos(d.layout)
		if err != nil {
			return err
		}
		if repos, err = pickRepos(all, have); err != nil {
			return err
		}
		if len(repos) == 0 {
			return errors.New("no repos selected")
		}
	}
	if err := feature.CheckRepos(d.layout, repos); err != nil {
		return err
	}
	// You typing in Herdr: return now and set up in the background. The agent running
	// f add (not a terminal) uses the repo right after, so it waits.
	lazy := interactive() && !d.noHerdr && herdr.Inside()
	if lazy {
		if err := setupInBackground(ctx, d, name, repos); err != nil {
			return err
		}
		info("setting up %s in the background; the agent gets it with your next prompt", strings.Join(repos, ", "))
	} else {
		if err := addRepos(ctx, d, name, repos); err != nil {
			return err
		}
		if _, err := feature.Sync(d.layout, name, ""); err != nil {
			return err
		}
		info("AGENTS.md updated")
	}
	if !d.noHerdr && herdr.Available(ctx, d.run) {
		for _, repo := range repos {
			if added, err := herdr.AddRepoTab(ctx, d.run, d.socket, name, feature.Dir(d.layout, name), repo); err != nil {
				return err
			} else if added {
				ok("added herdr tab %s", repo)
			}
		}
	}
	return nil
}

// prsOptions are the flags of `f prs`.
type prsOptions struct {
	refresh bool   // look up live (otherwise use .context/state.json)
	noOpen  bool   // don't open the browser
	asJSON  bool   // print JSON only
	addURL  string // record this PR URL and exit
	copy    bool   // copy "url: title" lines to the clipboard
}

// prsOutput is the --json shape of `f prs`.
type prsOutput struct {
	PRs         []model.PR        `json:"prs"`
	RefreshedAt time.Time         `json:"refreshed_at,omitzero"`
	Errors      map[string]string `json:"errors,omitempty"`
}

// prs shows the feature's PRs from its saved state (refreshing live if asked
// or if there's no state yet) and opens the active ones in the browser.
func prs(ctx context.Context, d deps, explicit string, opts prsOptions) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	if opts.addURL != "" {
		pr, err := feature.ParsePRURL(opts.addURL)
		if err != nil {
			return err
		}
		return feature.RecordPR(d.layout, name, pr)
	}

	state, err := feature.LoadState(d.layout, name)
	if err != nil {
		return err
	}
	var errs map[string]error
	if opts.refresh || state.PRsRefreshedAt.IsZero() {
		if state, errs, err = feature.RefreshPRs(ctx, d.run, d.layout, name); err != nil {
			return err
		}
	}

	if opts.asJSON {
		out := prsOutput{PRs: state.AllPRs(), RefreshedAt: state.PRsRefreshedAt, Errors: map[string]string{}}
		for repo, e := range errs {
			out.Errors[repo] = e.Error()
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	if opts.copy {
		return copyPRs(state.PRs)
	}
	printPRs(d, name, state.AllPRs(), errs)
	if !opts.refresh && errs == nil {
		info("as of %s ago (-r to refresh)", time.Since(state.PRsRefreshedAt).Round(time.Second))
	}
	if opts.noOpen {
		return nil
	}
	_, err = openPRs(state.PRs)
	return err
}

// openPRs opens the active PRs in the browser and returns how many.
func openPRs(prs []model.PR) (int, error) {
	var urls []string
	for _, p := range prs {
		if p.Status.IsActive() {
			urls = append(urls, p.URL)
		}
	}
	if len(urls) > 0 {
		if err := exec.Command("open", urls...).Run(); err != nil {
			return 0, fmt.Errorf("open browser: %w", err)
		}
	}
	return len(urls), nil
}

// copyPRs puts the active PRs on the clipboard.
func copyPRs(prs []model.PR) error {
	text, n, err := copyPRsQuietly(prs)
	if err != nil || n == 0 {
		info("no open PRs")
		return err
	}
	fmt.Print(text)
	ok("copied %d PR(s)", n)
	return nil
}

// copyPRsQuietly is copyPRs without output: the copied text and how many PRs.
func copyPRsQuietly(prs []model.PR) (string, int, error) {
	var active []model.PR
	for _, p := range prs {
		if p.Status.IsActive() {
			active = append(active, p)
		}
	}
	if len(active) == 0 {
		return "", 0, nil
	}
	text := model.PRClipboard(active)
	return text, len(active), copyToClipboard(text)
}

func printPRs(d deps, name string, list []model.PR, errs map[string]error) {
	byRepo := map[string][]model.PR{}
	for _, p := range list {
		byRepo[p.Repo] = append(byRepo[p.Repo], p)
	}
	repos, _ := feature.Repos(d.layout, name)
	sort.Strings(repos)
	for _, repo := range repos {
		fmt.Println(bold(repo))
		switch {
		case errs[repo] != nil:
			fmt.Printf("  %s\n", red("gh: "+errs[repo].Error()))
		case len(byRepo[repo]) == 0:
			fmt.Println(dim("  no PR"))
		}
		for i, p := range byRepo[repo] {
			indent := model.StackPrefix(byRepo[repo], i)
			conflict := ""
			if p.Problem != "" {
				conflict = red(" " + p.Problem)
			}
			status := string(p.Status)
			if p.Pending() {
				status = "merged" // into a branch whose open PR carries it on
				conflict = dim(" (into " + p.Base + ", on its way via that PR)")
			}
			fmt.Printf("  %s#%d %-7s %s%s\n  %s       %s\n", indent, p.Number, status, p.Title, conflict, strings.Repeat(" ", utf8.RuneCountInString(indent)), dim(p.URL))
		}
	}
}

// restore brings back a removed feature, reopens its beads issue, and opens
// it. With no name it lists the trash.
func restore(ctx context.Context, d deps, name string) error {
	if name == "" {
		trash := feature.Trash(d.layout)
		if len(trash) == 0 {
			info("trash is empty")
		}
		for _, t := range trash {
			fmt.Printf("%s  %s\n", t.Name, dim("removed "+feature.TrashAge(t)))
		}
		return nil
	}
	if err := restoreFeature(ctx, d, name); err != nil {
		return err
	}
	fmt.Println(green("restored " + name))
	return start(ctx, d, name, nil)
}

// restoreFeature brings back a removed feature and reopens its beads issue.
func restoreFeature(ctx context.Context, d deps, name string) error {
	if err := feature.Restore(ctx, d.run, d.layout, name); err != nil {
		return err
	}
	if info, _ := feature.LoadInfo(d.layout, name); info.Issue != "" {
		_ = beads.Reopen(ctx, d.run, d.layout.Base, info.Issue) // fails if it was left open: fine
	}
	return nil
}
