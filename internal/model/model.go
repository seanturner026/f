// Package model holds the domain types shared across f's packages.
package model

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// PRStatus is the lifecycle state of a pull request.
type PRStatus string

const (
	PRStatusDraft  PRStatus = "draft"
	PRStatusOpen   PRStatus = "open"
	PRStatusMerged PRStatus = "merged" // merged into the repo's default branch
	PRStatusClosed PRStatus = "closed"
	// PRStatusMergedOffTrunk is a PR merged into another branch: its change
	// isn't on the default branch, so nothing counts it as done.
	PRStatusMergedOffTrunk PRStatus = "merged_off_trunk"
)

// PRStatusFromGitHub maps gh's state ("OPEN", "MERGED", "CLOSED") and draft
// flag to a PRStatus. Unknown states are treated as open.
func PRStatusFromGitHub(state string, isDraft bool) PRStatus {
	switch state {
	case "MERGED":
		return PRStatusMerged
	case "CLOSED":
		return PRStatusClosed
	}
	if isDraft {
		return PRStatusDraft
	}
	return PRStatusOpen
}

// IsActive reports whether the PR still needs attention (open or draft).
func (s PRStatus) IsActive() bool { return s == PRStatusOpen || s == PRStatusDraft }

// PR is a pull request for a feature branch in one repo.
type PR struct {
	Repo     string   `json:"repo"`
	Number   int      `json:"number"`
	Title    string   `json:"title,omitempty"`
	URL      string   `json:"url"`
	Status   PRStatus `json:"status"`
	HeadOID  string   `json:"head_oid,omitempty"`
	MergeOID string   `json:"merge_oid,omitempty"` // the commit a merge put on the base branch (a squash: its only trace there)
	Head     string   `json:"head,omitempty"`      // head branch
	Base     string   `json:"base,omitempty"`      // base branch
	Trunk    string   `json:"trunk,omitempty"`     // the repo's default branch
	Stack    int      `json:"stack_pos,omitempty"` // 1 = bottom of a gh stack; 0 = not stacked
	Checks   []Check  `json:"checks,omitempty"`    // CI checks on the head commit

	Conflicting bool `json:"conflicting,omitempty"` // conflicts with its base (GitHub's mergeable)
	// Problem is what's wrong with the PR that CI can't tell you (MarkProblems):
	// it won't reach trunk, or it conflicts. Shown in red wherever PRs are.
	Problem string `json:"problem,omitempty"`
}

// OnTrunk sets each PR's Trunk and marks merges into any other branch whose
// change isn't in trunk (landed says, by merge commit; nil: never)
// PRStatusMergedOffTrunk, then sets each PR's Problem. prs are one repo's.
func OnTrunk(prs []PR, trunk string, landed func(mergeOID string) bool) {
	for i := range prs {
		prs[i].Trunk = trunk
		p := prs[i]
		if p.Status == PRStatusMerged && p.Base != "" && p.Base != trunk && (landed == nil || p.MergeOID == "" || !landed(p.MergeOID)) {
			prs[i].Status = PRStatusMergedOffTrunk
		}
	}
	for i := range prs {
		prs[i].Problem = prs[i].problem(prs)
	}
}

// WrongBase reports whether an active PR targets a branch other than trunk
// that has no active PR of its own: merging it wouldn't reach trunk.
func (p PR) WrongBase(prs []PR) bool {
	return p.Status.IsActive() && p.Trunk != "" && p.Base != "" && p.Base != p.Trunk && !p.carried(prs)
}

// carried reports whether p's base branch has an active PR of its own, which
// takes p's change on toward trunk.
func (p PR) carried(prs []PR) bool {
	return slices.ContainsFunc(prs, func(q PR) bool { return q.Repo == p.Repo && q.Head == p.Base && q.Status.IsActive() })
}

// Pending reports whether p merged into a branch whose open PR will take its
// change to trunk: nothing to show, and not merged yet either.
func (p PR) Pending() bool { return p.Status == PRStatusMergedOffTrunk && p.Problem == "" }

// problem is what's wrong with a PR that CI can't tell you, or "".
func (p PR) problem(prs []PR) string {
	switch {
	case p.Status == PRStatusMergedOffTrunk && !p.carried(prs):
		return "merged into " + p.Base + ", not " + p.Trunk
	case p.WrongBase(prs):
		return "targets " + p.Base + " (no open PR), not " + p.Trunk
	case p.Status.IsActive() && p.Conflicting:
		return "conflicts with " + p.Base
	}
	return ""
}

// Active is the open and draft PRs of prs.
func Active(prs []PR) []PR {
	var out []PR
	for _, p := range prs {
		if p.Status.IsActive() {
			out = append(out, p)
		}
	}
	return out
}

// Same reports whether p and o are the same pull request.
func (p PR) Same(o PR) bool { return p.Repo == o.Repo && p.Number == o.Number }

// CheckState is a CI check's outcome.
type CheckState string

const (
	CheckPass    CheckState = "pass"
	CheckFail    CheckState = "fail"
	CheckPending CheckState = "pending"
	CheckSkipped CheckState = "skipped"
)

// Check is one CI check (a GitHub Actions job or a commit status) on a PR.
type Check struct {
	Name  string     `json:"name"`
	State CheckState `json:"state"`
	URL   string     `json:"url,omitempty"`
}

// CIState is the combined CI state of a feature's active PRs.
type CIState string

const (
	CINone    CIState = ""        // no active PRs with checks
	CIPassing CIState = "passing" // every check passed (or was skipped)
	CIPending CIState = "pending" // some still running, none failed
	CIFailing CIState = "failing" // at least one failed
)

// CI combines the checks of the active PRs: failing beats pending beats
// passing. failing lists the repos with a failed check, in PR order.
func CI(prs []PR) (state CIState, failing []string) {
	pending, seen := false, false
	for _, p := range prs {
		if !p.Status.IsActive() {
			continue
		}
		failed := false
		for _, c := range p.Checks {
			seen = true
			switch c.State {
			case CheckFail:
				failed = true
			case CheckPending:
				pending = true
			}
		}
		if failed && !slices.Contains(failing, p.Repo) {
			failing = append(failing, p.Repo)
		}
	}
	switch {
	case len(failing) > 0:
		return CIFailing, failing
	case pending:
		return CIPending, nil
	case seen:
		return CIPassing, nil
	}
	return CINone, nil
}

// CISummary is a short CI label for the picker: "" (nothing to show), "✓",
// "⋯ running", or "✗ <failing repos>".
func CISummary(prs []PR) string {
	state, failing := CI(prs)
	switch state {
	case CIFailing:
		return "✗ " + strings.Join(failing, ", ")
	case CIPending:
		return "⋯ running"
	case CIPassing:
		return "✓"
	}
	return ""
}

// Conflicts lists the repos with an active PR that conflicts with its base.
func Conflicts(prs []PR) []string {
	var repos []string
	for _, p := range prs {
		if p.Status.IsActive() && p.Conflicting && !slices.Contains(repos, p.Repo) {
			repos = append(repos, p.Repo)
		}
	}
	return repos
}

// OffTrunk returns the repos with a PR merged into, or targeting, a branch
// other than trunk that won't get it there.
func OffTrunk(prs []PR) []string {
	var repos []string
	for _, p := range prs {
		if ((p.Status == PRStatusMergedOffTrunk && !p.Pending()) || p.WrongBase(prs)) && !slices.Contains(repos, p.Repo) {
			repos = append(repos, p.Repo)
		}
	}
	return repos
}

// prStatusOrder is the display order for PR summaries.
var prStatusOrder = []PRStatus{PRStatusOpen, PRStatusDraft, PRStatusMerged, PRStatusMergedOffTrunk, PRStatusClosed}

// prStatusLabel is how PRSummary names a status, if not by its value.
var prStatusLabel = map[PRStatus]string{PRStatusMergedOffTrunk: "merged off trunk"}

// PRSummary counts PRs by status, e.g. "1 open · 2 merged" ("" if none).
func PRSummary(prs []PR) string {
	counts := map[PRStatus]int{}
	for _, p := range prs {
		if !p.Pending() {
			counts[p.Status]++
		}
	}
	var parts []string
	for _, s := range prStatusOrder {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], cmp.Or(prStatusLabel[s], string(s))))
		}
	}
	return strings.Join(parts, " · ")
}

// StackPrefix returns the tree prefix for prs[i]: "" for unstacked PRs and the
// lowest stacked PR of its repo, "├── " for the ones above it, and "└── " for
// the last of them (as in `tree`):
//
//	url: bottom
//	├── url: middle
//	└── url: top
func StackPrefix(prs []PR, i int) string {
	p := prs[i]
	if p.Stack == 0 {
		return ""
	}
	lowest, last := p.Stack, -1
	for j, q := range prs {
		if q.Repo == p.Repo && q.Stack > 0 {
			lowest = min(lowest, q.Stack)
			last = j
		}
	}
	switch {
	case p.Stack == lowest:
		return ""
	case i == last:
		return "└── "
	default:
		return "├── "
	}
}

// PRClipboard formats PRs one per line as "url: title", stacked PRs prefixed
// with their position ("1/3 " bottom first): a StackPrefix tree doesn't line
// up in Slack's proportional font.
func PRClipboard(prs []PR) string {
	var b strings.Builder
	for i, p := range prs {
		fmt.Fprintf(&b, "%s%s: %s\n", stackLabel(prs, i), p.URL, p.Title)
	}
	return b.String()
}

// stackLabel is "k/n " for the kth of n stacked PRs of prs[i]'s repo present in
// prs (bottom first), or "" for an unstacked PR or a stack of one.
func stackLabel(prs []PR, i int) string {
	if prs[i].Stack == 0 {
		return ""
	}
	k, n := 0, 0
	for j, p := range prs {
		if p.Repo == prs[i].Repo && p.Stack > 0 {
			n++
			if j <= i {
				k++
			}
		}
	}
	if n < 2 {
		return ""
	}
	return fmt.Sprintf("%d/%d ", k, n)
}

// Comment is a review comment on a line range, waiting to be sent to the agent.
type Comment struct {
	ID    int    `json:"id"`
	File  string `json:"file"` // relative to the feature root, e.g. "argocd/apps/x.yaml"
	Line1 int    `json:"line1"`
	Line2 int    `json:"line2"`
	Code  string `json:"code"` // the commented lines when the comment was made
	Lang  string `json:"lang,omitempty"`
	Note  string `json:"note"`
}

// CommentsMessage formats comments as one prompt for the agent.
func CommentsMessage(comments []Comment) string {
	var b strings.Builder
	b.WriteString("Review comments:\n")
	for i, c := range comments {
		where := c.File // a whole file, or a repo for a whole-review comment
		if c.Line1 > 0 {
			where += ":" + fmt.Sprint(c.Line1)
			if c.Line2 != c.Line1 {
				where += fmt.Sprintf("-%d", c.Line2)
			}
		}
		fmt.Fprintf(&b, "\n%d. %s\n", i+1, where)
		if c.Code != "" {
			fmt.Fprintf(&b, "```%s\n%s\n```\n", c.Lang, c.Code)
		}
		fmt.Fprintf(&b, "→ %s\n", c.Note)
	}
	return b.String()
}

// ReviewThread is an unresolved review conversation on a PR.
type ReviewThread struct {
	Path     string          // file the thread is on
	Line     int             // 0 for an outdated thread (GitHub has no current line)
	DiffHunk string          // the diff context the reviewer saw
	Comments []ReviewComment // first comment, then replies
}

// ReviewComment is one comment of a review thread.
type ReviewComment struct{ Author, Body string }

// PRReview is a PR's unresolved review threads.
type PRReview struct {
	PR      PR
	Threads []ReviewThread
}

// reviewHunkLines is how much of a thread's diff context goes in the prompt:
// GitHub's hunk ends at the commented line.
const reviewHunkLines = 6

// ReviewMessage formats unresolved review threads as one prompt. Resolving
// them on GitHub stays with the user.
func ReviewMessage(reviews []PRReview) string {
	var b strings.Builder
	b.WriteString("Unresolved review comments on this feature's PRs. Address them; don't resolve the threads on GitHub (I will):\n")
	for _, r := range reviews {
		fmt.Fprintf(&b, "\n## %s #%d %s\n%s\n", r.PR.Repo, r.PR.Number, r.PR.Title, r.PR.URL)
		for i, t := range r.Threads {
			where := t.Path + " (outdated: the code moved since)"
			if t.Line > 0 {
				where = fmt.Sprintf("%s:%d", t.Path, t.Line)
			}
			fmt.Fprintf(&b, "\n%d. %s\n", i+1, where)
			if hunk := strings.Split(strings.TrimRight(t.DiffHunk, "\n"), "\n"); t.DiffHunk != "" {
				fmt.Fprintf(&b, "```diff\n%s\n```\n", strings.Join(hunk[max(0, len(hunk)-reviewHunkLines):], "\n"))
			}
			for j, c := range t.Comments {
				lead := "→"
				if j > 0 {
					lead = "  ↳"
				}
				fmt.Fprintf(&b, "%s @%s: %s\n", lead, c.Author, strings.ReplaceAll(strings.TrimSpace(c.Body), "\n", "\n    "))
			}
		}
	}
	return b.String()
}

// Plan is the progress of a feature's beads issue: its child issues.
type Plan struct {
	Issue string `json:"issue"`
	Total int    `json:"total"`
	Done  int    `json:"done"`
	Next  string `json:"next,omitempty"` // first ready child
}

// PlanSummary is e.g. "3/5 done · next: upgrade webapp" ("" without children).
func PlanSummary(p Plan) string {
	if p.Total == 0 {
		return ""
	}
	s := fmt.Sprintf("%d/%d done", p.Done, p.Total)
	if p.Next != "" {
		s += " · next: " + p.Next
	}
	return s
}

// StepStatus is a beads issue's status.
type StepStatus string

const (
	StepOpen       StepStatus = "open"
	StepInProgress StepStatus = "in_progress"
	StepBlocked    StepStatus = "blocked"
	StepDeferred   StepStatus = "deferred"
	StepClosed     StepStatus = "closed"
)

// Step is one child step of a feature's beads issue.
type Step struct {
	ID        string
	Title     string
	Status    StepStatus
	BlockedBy []string // steps this one depends on ("blocks" dependencies)
	PRs       []string // URLs of the step's PRs (its external ref): f closes it when all have merged
}

// MergedSteps returns the open steps whose linked PRs have all merged, by
// status (a PR it can't tell about counts as not merged). GitHub decides when a
// linked step is done; steps without PRs are closed by hand.
func MergedSteps(steps []Step, status func(url string) PRStatus) []Step {
	var done []Step
	for _, s := range steps {
		if s.Status == StepClosed || len(s.PRs) == 0 {
			continue
		}
		if !slices.ContainsFunc(s.PRs, func(u string) bool { return status(u) != PRStatusMerged }) {
			done = append(done, s)
		}
	}
	return done
}

// stepGroup is a section of PlanView, in display order.
type stepGroup struct {
	title, mark string
}

var (
	groupInProgress = stepGroup{"In progress", "◐"}
	groupReady      = stepGroup{"Ready", "○"}
	groupBlocked    = stepGroup{"Blocked", "●"}
	groupDeferred   = stepGroup{"Deferred", "❄"}
	groupDone       = stepGroup{"Done", "✓"}
	planGroups      = []stepGroup{groupInProgress, groupReady, groupBlocked, groupDeferred, groupDone}
)

// groupSteps sorts steps into their stepGroup, each group in ID order, and
// returns what each step waits on: its unfinished "blocks" dependencies.
func groupSteps(steps []Step) (grouped map[stepGroup][]Step, waiting map[string][]string) {
	byID := map[string]Step{}
	for _, s := range steps {
		byID[s.ID] = s
	}
	grouped, waiting = map[stepGroup][]Step{}, map[string][]string{}
	for _, s := range steps {
		for _, id := range s.BlockedBy {
			if dep, ok := byID[id]; ok && dep.Status != StepClosed {
				waiting[s.ID] = append(waiting[s.ID], id)
			}
		}
		g := groupReady
		switch {
		case s.Status == StepClosed:
			g = groupDone
		case s.Status == StepInProgress:
			g = groupInProgress
		case s.Status == StepDeferred:
			g = groupDeferred
		case s.Status == StepBlocked || len(waiting[s.ID]) > 0:
			g = groupBlocked
		}
		grouped[g] = append(grouped[g], s)
	}
	for _, g := range grouped {
		slices.SortStableFunc(g, func(a, b Step) int { return compareStepIDs(a.ID, b.ID) })
	}
	return grouped, waiting
}

// PlanOf summarizes a feature's steps for the picker, grouped as in PlanView:
// Next is the first ready step.
func PlanOf(issue string, steps []Step) Plan {
	grouped, _ := groupSteps(steps)
	p := Plan{Issue: issue, Total: len(steps), Done: len(grouped[groupDone])}
	if ready := grouped[groupReady]; len(ready) > 0 {
		p.Next = ready[0].Title
	}
	return p
}

// PlanView renders a feature's plan for people: steps grouped by what you can
// do about them (in progress, ready, blocked, deferred, done), each blocked
// step with the unfinished steps it waits on.
func PlanView(name, issue string, steps []Step) string {
	grouped, waiting := groupSteps(steps)
	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s) · %d/%d done\n", name, issue, len(grouped[groupDone]), len(steps))
	if len(steps) == 0 {
		b.WriteString("no steps yet (the agent plans them as child issues for multi-step work)\n")
		return b.String()
	}
	for _, g := range planGroups {
		if len(grouped[g]) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n%s\n", g.title)
		for _, s := range grouped[g] {
			fmt.Fprintf(&b, "  %s %s  %s\n", g.mark, s.ID, s.Title)
			if w := waiting[s.ID]; len(w) > 0 {
				fmt.Fprintf(&b, "      waits on %s\n", strings.Join(w, ", "))
			}
		}
	}
	return b.String()
}

// PlanTree renders what's left of a feature's plan as a dependency tree:
// unfinished steps that wait on nothing unfinished at the top, each other one
// under the first unfinished step it waits on. Done steps are only counted.
func PlanTree(name, issue string, all []Step) string {
	grouped, _ := groupSteps(all)
	steps := slices.DeleteFunc(slices.Clone(all), func(s Step) bool { return s.Status == StepClosed })
	mark := map[string]string{}
	for g, ss := range grouped {
		for _, s := range ss {
			mark[s.ID] = g.mark
		}
	}
	inPlan := map[string]bool{}
	for _, s := range steps {
		inPlan[s.ID] = true
	}
	children := map[string][]Step{}
	also := map[string][]string{} // waits-on beyond the step it's drawn under
	var roots []Step
	for _, s := range steps {
		var deps []string
		for _, id := range s.BlockedBy {
			if inPlan[id] {
				deps = append(deps, id)
			}
		}
		if len(deps) == 0 {
			roots = append(roots, s)
			continue
		}
		children[deps[0]] = append(children[deps[0]], s)
		also[s.ID] = deps[1:]
	}
	byID := func(a, b Step) int { return compareStepIDs(a.ID, b.ID) }
	slices.SortStableFunc(roots, byID)
	for _, c := range children {
		slices.SortStableFunc(c, byID)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s (%s) · %d/%d done\n", name, issue, len(grouped[groupDone]), len(all))
	switch {
	case len(all) == 0:
		b.WriteString("no steps yet (the agent plans them as child issues for multi-step work)\n")
		return b.String()
	case len(steps) == 0:
		b.WriteString("all done\n")
		return b.String()
	}
	seen := map[string]bool{}
	var walk func(s Step, indent, branch string)
	walk = func(s Step, indent, branch string) {
		seen[s.ID] = true
		fmt.Fprintf(&b, "%s%s%s %s  %s\n", indent, branch, mark[s.ID], stepNumber(issue, s.ID), s.Title)
		next := indent
		switch branch {
		case "├─ ":
			next += "│  "
		case "└─ ":
			next += "   "
		}
		kids := children[s.ID]
		if a := also[s.ID]; len(a) > 0 {
			pipe := "   " // under the step, continuing its children's line if it has any
			if slices.ContainsFunc(kids, func(c Step) bool { return !seen[c.ID] }) {
				pipe = "│  "
			}
			nums := make([]string, len(a))
			for i, id := range a {
				nums[i] = stepNumber(issue, id)
			}
			fmt.Fprintf(&b, "%s%s+ waits on %s\n", next, pipe, strings.Join(nums, ", "))
		}
		for i, c := range kids {
			if seen[c.ID] {
				continue
			}
			if i == len(kids)-1 {
				walk(c, next, "└─ ")
			} else {
				walk(c, next, "├─ ")
			}
		}
	}
	for _, r := range roots {
		walk(r, "", "")
	}
	// Steps in a dependency cycle have no root: list them flat rather than drop them.
	for _, s := range steps {
		if !seen[s.ID] {
			walk(s, "", "")
		}
	}
	return b.String()
}

// stepNumber is a step's ID without its feature issue's prefix ("f-jry.3" → "3").
func stepNumber(issue, id string) string { return strings.TrimPrefix(id, issue+".") }

// compareStepIDs orders "f-3vh.2" before "f-3vh.10" (numeric suffix).
func compareStepIDs(a, b string) int {
	num := func(id string) int {
		n := 0
		if i := strings.LastIndex(id, "."); i >= 0 {
			fmt.Sscanf(id[i+1:], "%d", &n)
		}
		return n
	}
	if c := num(a) - num(b); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}
