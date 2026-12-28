package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/seanturner026/f/internal/comments"
	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/github"
	"github.com/seanturner026/f/internal/model"
)

const ciLogLines = 150 // per failed job

// ciFailure is one failed check with what we could get of its log, or a PR
// problem CI can't see (it won't reach trunk, or it conflicts).
type ciFailure struct {
	pr      model.PR
	problem string // model.PR.Problem; check is empty
	check   model.Check
	repo    string // "<owner>/<repo>" of an Actions job; "" if not Actions
	job     string // Actions job ID; "" if not Actions
	log     string // excerpt; "" if unavailable
	logErr  error
}

// ciFix refreshes the feature's PRs, collects merge conflicts and failing
// checks (with failed job logs for GitHub Actions) and asks the agent to fix
// them and push.
// With print, it writes the prompt to stdout instead (/ci).
func ciFix(ctx context.Context, d deps, explicit string, print bool) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	if print {
		msg, n, err := ciFixPrompt(ctx, d, name)
		if err == nil && n > 0 {
			fmt.Print(msg)
		}
		return err // nothing printed: /fci says there's nothing to fix
	}
	n, err := sendCIFix(ctx, d, name)
	switch {
	case err != nil:
		return err
	case n == 0:
		info("no failing checks or conflicts")
	default:
		ok("sent %d failing check(s) and conflict(s) to the agent", n)
	}
	return nil
}

// ciFixPrompt refreshes PRs and builds the prompt; n counts failing checks and conflicts.
func ciFixPrompt(ctx context.Context, d deps, name string) (msg string, n int, err error) {
	state, _, err := feature.RefreshPRs(ctx, d.run, d.layout, name)
	if err != nil {
		return "", 0, err
	}
	failures := collectFailures(state.PRs)
	if len(failures) == 0 {
		return "", 0, nil
	}
	fetchLogs(ctx, d, name, failures)
	return ciPrompt(failures), len(failures), nil
}

// sendCIFix sends the prompt to the feature's agent (via Herdr); if that fails
// the prompt is copied to the clipboard.
func sendCIFix(ctx context.Context, d deps, name string) (int, error) {
	msg, n, err := ciFixPrompt(ctx, d, name)
	if err != nil || n == 0 {
		return 0, err
	}
	if err := promptOrCopy(ctx, comments.HerdrTUI{Run: d.run, Dir: feature.Dir(d.layout, name)}, msg); err != nil {
		return n, fmt.Errorf("%w (prompt copied to clipboard)", err)
	}
	return n, nil
}

func collectFailures(prs []model.PR) []*ciFailure {
	var out []*ciFailure
	for _, p := range prs {
		if p.Status == model.PRStatusMergedOffTrunk && !p.Pending() {
			out = append(out, &ciFailure{pr: p, problem: p.Problem})
			continue
		}
		if !p.Status.IsActive() {
			continue
		}
		if p.Problem != "" {
			out = append(out, &ciFailure{pr: p, problem: p.Problem})
		}
		for _, c := range p.Checks {
			if c.State != model.CheckFail {
				continue
			}
			f := &ciFailure{pr: p, check: c}
			f.repo, f.job, _ = github.JobRef(c.URL)
			out = append(out, f)
		}
	}
	return out
}

func fetchLogs(ctx context.Context, d deps, name string, failures []*ciFailure) {
	var wg sync.WaitGroup
	for _, f := range failures {
		if f.job == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := github.FailedJobLog(ctx, d.run, feature.RepoDir(d.layout, name, f.pr.Repo), f.check.URL)
			if err != nil {
				f.logErr = err
				return
			}
			f.log = github.LogExcerpt(raw, ciLogLines)
		}()
	}
	wg.Wait()
}

// ciPrompt asks the agent to diagnose, fix and push, grouped by PR.
func ciPrompt(failures []*ciFailure) string {
	var b strings.Builder
	b.WriteString("This feature's PRs need fixing. For a PR that won't reach the default branch (merged into, or targeting, " +
		"a branch with no open PR): get its change onto the default branch: retarget an open one (`gh pr edit <n> --base <default>`); " +
		"for one already merged elsewhere, open a new PR to the default branch with that change. For each conflict: rebase the branch onto its base, resolve the conflicts " +
		"keeping what both sides meant (a stack: `gh stack rebase`, bottom up), check it still builds, and force-push with lease. " +
		"For each failing check: find the cause (read the code and the log), fix it, then commit and push so CI runs again. " +
		"Ask me first only if the fix changes behavior or is a judgment call.\n")
	var lastPR string
	for _, f := range failures {
		if key := f.pr.URL; key != lastPR {
			lastPR = key
			fmt.Fprintf(&b, "\n## %s #%d %s\n%s\n", f.pr.Repo, f.pr.Number, f.pr.Title, f.pr.URL)
		}
		if f.problem != "" {
			fmt.Fprintf(&b, "\n### ✗ %s\n", f.problem)
			continue
		}
		fmt.Fprintf(&b, "\n### ✗ %s\n", f.check.Name)
		if f.check.URL != "" {
			fmt.Fprintf(&b, "%s\n", f.check.URL)
		}
		switch {
		case f.log != "":
			fmt.Fprintf(&b, "Failed steps, last %d lines (full: `gh run view --job %s --log-failed -R %s`):\n```\n%s\n```\n", ciLogLines, f.job, f.repo, f.log)
		case f.logErr != nil:
			fmt.Fprintf(&b, "Couldn't get the log: %v\n", f.logErr)
		default:
			b.WriteString("Not a GitHub Actions job: no log here. Read it from the CI system in the link (the feature's AGENTS.md may say how).\n")
		}
	}
	return b.String()
}
