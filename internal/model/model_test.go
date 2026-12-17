package model_test

import (
	"strings"
	"testing"

	"github.com/seanturner026/f/internal/model"
)

func TestPRStatusFromGitHub(t *testing.T) {
	tests := []struct {
		name    string
		state   string
		isDraft bool
		want    model.PRStatus
	}{
		{name: "open", state: "OPEN", want: model.PRStatusOpen},
		{name: "draft", state: "OPEN", isDraft: true, want: model.PRStatusDraft},
		{name: "merged", state: "MERGED", want: model.PRStatusMerged},
		{name: "merged draft flag ignored", state: "MERGED", isDraft: true, want: model.PRStatusMerged},
		{name: "closed", state: "CLOSED", want: model.PRStatusClosed},
		{name: "unknown treated as open", state: "WEIRD", want: model.PRStatusOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.PRStatusFromGitHub(tt.state, tt.isDraft); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPRStatusIsActive(t *testing.T) {
	tests := []struct {
		status model.PRStatus
		want   bool
	}{
		{model.PRStatusOpen, true},
		{model.PRStatusDraft, true},
		{model.PRStatusMerged, false},
		{model.PRStatusClosed, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.status), func(t *testing.T) {
			if got := tt.status.IsActive(); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestPRSummary(t *testing.T) {
	tests := []struct {
		name string
		prs  []model.PR
		want string
	}{
		{name: "none", want: ""},
		{name: "ordered by status", prs: []model.PR{{Status: model.PRStatusMerged}, {Status: model.PRStatusOpen}, {Status: model.PRStatusMerged}}, want: "1 open · 2 merged"},
		{name: "draft and closed", prs: []model.PR{{Status: model.PRStatusClosed}, {Status: model.PRStatusDraft}}, want: "1 draft · 1 closed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.PRSummary(tt.prs); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPRClipboard(t *testing.T) {
	tests := []struct {
		name string
		prs  []model.PR
		want string
	}{
		{name: "none", want: ""},
		{
			name: "one per line",
			prs:  []model.PR{{URL: "https://gh/a/pull/1", Title: "Add ACK"}, {URL: "https://gh/b/pull/2", Title: "Add IRSA"}},
			want: "https://gh/a/pull/1: Add ACK\nhttps://gh/b/pull/2: Add IRSA\n",
		},
		{
			name: "stack labelled by position, other repo flat",
			prs: []model.PR{
				{Repo: "a", URL: "u1", Title: "bottom", Stack: 1},
				{Repo: "a", URL: "u2", Title: "middle", Stack: 2},
				{Repo: "a", URL: "u3", Title: "top", Stack: 3},
				{Repo: "b", URL: "u4", Title: "flat"},
			},
			want: "1/3 u1: bottom\n2/3 u2: middle\n3/3 u3: top\nu4: flat\n",
		},
		{
			name: "merged bottom filtered out: numbered among what's left",
			prs:  []model.PR{{Repo: "a", URL: "u2", Title: "middle", Stack: 2}, {Repo: "a", URL: "u3", Title: "top", Stack: 3}},
			want: "1/2 u2: middle\n2/2 u3: top\n",
		},
		{
			name: "stack of one: no label",
			prs:  []model.PR{{Repo: "a", URL: "u1", Title: "only", Stack: 1}},
			want: "u1: only\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.PRClipboard(tt.prs); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCommentsMessage(t *testing.T) {
	tests := []struct {
		name     string
		comments []model.Comment
		want     string
	}{
		{
			name:     "single line",
			comments: []model.Comment{{File: "a/x.go", Line1: 3, Line2: 3, Code: "x := 1", Lang: "go", Note: "rename x"}},
			want:     "Review comments:\n\n1. a/x.go:3\n```go\nx := 1\n```\n→ rename x\n",
		},
		{
			name: "range and numbering",
			comments: []model.Comment{
				{File: "a/x.go", Line1: 1, Line2: 1, Code: "a", Note: "n1"},
				{File: "b/y.tf", Line1: 2, Line2: 4, Code: "b\nc\nd", Lang: "terraform", Note: "n2"},
			},
			want: "Review comments:\n\n1. a/x.go:1\n```\na\n```\n→ n1\n\n2. b/y.tf:2-4\n```terraform\nb\nc\nd\n```\n→ n2\n",
		},
		{
			name: "whole file, whole review, no code",
			comments: []model.Comment{
				{File: "a/x.go", Note: "split this file"},
				{File: "a", Note: "looks good overall"},
				{File: "a/y.go", Line1: 5, Line2: 5, Note: "(on the removed lines) why?"},
			},
			want: "Review comments:\n\n1. a/x.go\n→ split this file\n\n2. a\n→ looks good overall\n\n3. a/y.go:5\n→ (on the removed lines) why?\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.CommentsMessage(tt.comments); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestPlanSummary(t *testing.T) {
	tests := []struct {
		name string
		plan model.Plan
		want string
	}{
		{name: "no children", plan: model.Plan{Issue: "f-1"}, want: ""},
		{name: "with next", plan: model.Plan{Total: 5, Done: 3, Next: "upgrade webapp"}, want: "3/5 done · next: upgrade webapp"},
		{name: "all done", plan: model.Plan{Total: 2, Done: 2}, want: "2/2 done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.PlanSummary(tt.plan); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCISummary(t *testing.T) {
	pass := model.Check{Name: "lint", State: model.CheckPass}
	fail := model.Check{Name: "build", State: model.CheckFail}
	pending := model.Check{Name: "plan", State: model.CheckPending}
	skipped := model.Check{Name: "deploy", State: model.CheckSkipped}
	pr := func(repo string, status model.PRStatus, checks ...model.Check) model.PR {
		return model.PR{Repo: repo, Status: status, Checks: checks}
	}
	tests := []struct {
		name string
		prs  []model.PR
		want string
	}{
		{name: "no PRs", want: ""},
		{name: "no checks", prs: []model.PR{pr("argocd", model.PRStatusOpen)}, want: ""},
		{name: "passing", prs: []model.PR{pr("argocd", model.PRStatusOpen, pass, skipped)}, want: "✓"},
		{name: "pending", prs: []model.PR{pr("argocd", model.PRStatusOpen, pass, pending)}, want: "⋯ running"},
		{
			name: "failing beats pending, repos listed once",
			prs: []model.PR{
				pr("argocd", model.PRStatusOpen, fail, pending),
				pr("tf", model.PRStatusDraft, fail),
				pr("argocd", model.PRStatusOpen, fail),
			},
			want: "✗ argocd, tf",
		},
		{name: "merged PRs ignored", prs: []model.PR{pr("argocd", model.PRStatusMerged, fail)}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := model.CISummary(tt.prs); got != tt.want {
				t.Errorf("CISummary() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPlanView(t *testing.T) {
	steps := []model.Step{
		{ID: "f-1.10", Title: "argocd app", Status: model.StepInProgress},
		{ID: "f-1.9", Title: "e2e", Status: model.StepOpen, BlockedBy: []string{"f-1.10", "f-1.2"}},
		{ID: "f-1.2", Title: "dispatcher", Status: model.StepClosed},
		{ID: "f-1.6", Title: "monitors", Status: model.StepOpen},
		{ID: "f-1.3", Title: "trigger", Status: model.StepOpen, BlockedBy: []string{"f-1.2"}}, // dep done: ready
	}
	want := `sqs (f-1) · 1/5 done

In progress
  ◐ f-1.10  argocd app

Ready
  ○ f-1.3  trigger
  ○ f-1.6  monitors

Blocked
  ● f-1.9  e2e
      waits on f-1.10

Done
  ✓ f-1.2  dispatcher
`
	if got := model.PlanView("sqs", "f-1", steps); got != want {
		t.Errorf("PlanView:\n%s\nwant:\n%s", got, want)
	}
}

func TestMergedSteps(t *testing.T) {
	status := map[string]model.PRStatus{"a": model.PRStatusMerged, "b": model.PRStatusMerged, "c": model.PRStatusOpen}
	steps := []model.Step{
		{ID: "1", Status: model.StepInProgress, PRs: []string{"a"}},       // merged
		{ID: "2", Status: model.StepOpen, PRs: []string{"a", "b"}},        // all merged (staging + prod)
		{ID: "3", Status: model.StepInProgress, PRs: []string{"a", "c"}},  // prod still open
		{ID: "4", Status: model.StepInProgress, PRs: []string{"unknown"}}, // can't tell: keep
		{ID: "5", Status: model.StepInProgress},                           // no PR: by hand
		{ID: "6", Status: model.StepClosed, PRs: []string{"a"}},           // already closed
	}
	got := model.MergedSteps(steps, func(u string) model.PRStatus { return status[u] })
	var ids []string
	for _, s := range got {
		ids = append(ids, s.ID)
	}
	if strings.Join(ids, ",") != "1,2" {
		t.Errorf("MergedSteps = %v, want 1,2", ids)
	}
}

func TestReviewMessage(t *testing.T) {
	got := model.ReviewMessage([]model.PRReview{{
		PR: model.PR{Repo: "api", Number: 4, Title: "Add x", URL: "u4"},
		Threads: []model.ReviewThread{
			{Path: "x.go", Line: 3, DiffHunk: "@@ -1,8 +1,8 @@\n a\n b\n c\n d\n e\n f\n+g", Comments: []model.ReviewComment{{Author: "rev", Body: "two\nlines"}, {Author: "me", Body: "ok"}}},
			{Path: "y.go", Comments: []model.ReviewComment{{Author: "rev", Body: "gone?"}}},
		},
	}})
	want := "Unresolved review comments on this feature's PRs. Address them; don't resolve the threads on GitHub (I will):\n" +
		"\n## api #4 Add x\nu4\n" +
		"\n1. x.go:3\n```diff\n b\n c\n d\n e\n f\n+g\n```\n→ @rev: two\n    lines\n  ↳ @me: ok\n" +
		"\n2. y.go (outdated: the code moved since)\n→ @rev: gone?\n"
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestPlanTreeShowsWhatsLeft(t *testing.T) {
	steps := []model.Step{
		{ID: "f-1.1", Title: "spike", Status: model.StepClosed},
		{ID: "f-1.2", Title: "build", Status: model.StepInProgress, BlockedBy: []string{"f-1.1"}},
		{ID: "f-1.3", Title: "roll out", Status: model.StepOpen, BlockedBy: []string{"f-1.2", "f-1.1", "f-1.4"}},
		{ID: "f-1.4", Title: "docs", Status: model.StepOpen},
	}
	want := "feat (f-1) · 1/4 done\n" +
		"◐ 2  build\n" +
		"└─ ● 3  roll out\n" +
		"      + waits on 4\n" +
		"○ 4  docs\n"
	if got := model.PlanTree("feat", "f-1", steps); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	for i := range steps {
		steps[i].Status = model.StepClosed
	}
	if got := model.PlanTree("feat", "f-1", steps); got != "feat (f-1) · 4/4 done\nall done\n" {
		t.Errorf("all closed: got %q", got)
	}
}

func TestOnTrunk(t *testing.T) {
	prs := []model.PR{
		{Repo: "a", Number: 1, Status: model.PRStatusMerged, Head: "feat", Base: "main"},
		{Repo: "a", Number: 2, Status: model.PRStatusMerged, Head: "feat-x", Base: "feat"},
		{Repo: "a", Number: 3, Status: model.PRStatusOpen, Head: "feat-y", Base: "feat"},
		{Repo: "a", Number: 4, Status: model.PRStatusOpen, Head: "feat-z", Base: "feat-y"},
		{Repo: "a", Number: 5, Status: model.PRStatusOpen, Head: "feat-w", Base: "main", Conflicting: true},
		{Repo: "a", Number: 6, Status: model.PRStatusMerged, Head: "feat-v", Base: "feat", MergeOID: "landed"},
		{Repo: "a", Number: 7, Status: model.PRStatusMerged, Head: "feat-u", Base: "feat-y"},
	}
	model.OnTrunk(prs, "main", func(oid string) bool { return oid == "landed" })
	want := []struct {
		status  model.PRStatus
		problem string
	}{
		{model.PRStatusMerged, ""},
		{model.PRStatusMergedOffTrunk, "merged into feat, not main"},
		{model.PRStatusOpen, "targets feat (no open PR), not main"},
		{model.PRStatusOpen, ""}, // stacked on #3, which is open
		{model.PRStatusOpen, "conflicts with main"},
		{model.PRStatusMerged, ""},         // merged into feat, but its change reached main
		{model.PRStatusMergedOffTrunk, ""}, // merged into feat-y, whose open #3 carries it
	}
	for i, w := range want {
		if prs[i].Status != w.status || prs[i].Problem != w.problem {
			t.Errorf("#%d: status %q problem %q, want %q %q", prs[i].Number, prs[i].Status, prs[i].Problem, w.status, w.problem)
		}
	}
	if got := model.OffTrunk(prs); len(got) != 1 || got[0] != "a" {
		t.Errorf("OffTrunk = %v, want [a]", got)
	}
	if got := model.PRSummary(prs); got != "3 open · 2 merged · 1 merged off trunk" {
		t.Errorf("PRSummary = %q", got)
	}
}

func TestActive(t *testing.T) {
	t.Parallel()
	prs := []model.PR{
		{Number: 1, Status: model.PRStatusOpen},
		{Number: 2, Status: model.PRStatusMerged},
		{Number: 3, Status: model.PRStatusDraft},
		{Number: 4, Status: model.PRStatusClosed},
	}
	got := model.Active(prs)
	if len(got) != 2 || got[0].Number != 1 || got[1].Number != 3 {
		t.Errorf("Active = %+v, want #1 and #3", got)
	}
}
