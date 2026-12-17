package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/model"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func TestPickerTable(t *testing.T) {
	rows := []pickerRow{
		{name: "install-ack", status: statusIdle, prs: []model.PR{{Status: model.PRStatusMerged}}},
		{name: "webapp", current: true, status: statusWorking, prs: []model.PR{{Repo: "argocd", Status: model.PRStatusOpen, Checks: []model.Check{{State: model.CheckFail}}}}},
		{name: "pr-out", status: statusIdle, shelf: feature.ShelfReview},
		{name: "later", status: statusIdle, shelf: feature.ShelfBacklog},
		{name: "zzz", status: statusClosed, shelf: feature.ShelfBacklog},
	}
	titles, lines := pickerTable(rows)

	want := []string{
		"  FEATURE      AGENT    CI        PRS       PLAN",
		"install-ack\t  install-ack  idle     —         1 merged  —",
		"webapp\t● webapp       working  ✗ argocd  1 open    —",
		"\t── awaiting review " + strings.Repeat("─", 40),
		"pr-out\t  pr-out       idle     —         —         —",
		"\t── backlog " + strings.Repeat("─", 40),
		"later\t  later        idle     —         —         —",
		"zzz\t  zzz          asleep   —         —         —",
	}
	if len(lines) != len(want)-1 {
		t.Fatalf("got %d lines, want %d", len(lines), len(want)-1)
	}
	got := append([]string{titles}, lines...)
	for i := range want {
		if g := ansi.ReplaceAllString(got[i], ""); g != want[i] {
			t.Errorf("line %d:\n got %q\nwant %q", i, g, want[i])
		}
	}
}

func TestAttention(t *testing.T) {
	failing := []model.PR{{Repo: "argocd", Status: model.PRStatusOpen, Checks: []model.Check{{State: model.CheckFail}}}}
	idleFailing := pickerRow{status: statusIdle, prs: failing}
	if got, want := attention(idleFailing), statusRank[statusNeedsYou]; got != want {
		t.Errorf("idle with failing CI: attention = %d, want %d (needs you)", got, want)
	}
	if got, want := attention(pickerRow{status: statusIdle}), statusRank[statusIdle]; got != want {
		t.Errorf("idle: attention = %d, want %d", got, want)
	}
	if got, want := attention(pickerRow{status: statusUnread}), statusRank[statusNeedsYou]; got != want {
		t.Errorf("unread: attention = %d, want %d (needs you)", got, want)
	}
}

func TestConflicts(t *testing.T) {
	conflicted := []model.PR{
		{Repo: "ops", Status: model.PRStatusOpen, Conflicting: true},
		{Repo: "core", Status: model.PRStatusOpen, Checks: []model.Check{{State: model.CheckFail}}},
		{Repo: "old", Status: model.PRStatusMerged, Conflicting: true},
	}
	model.OnTrunk(conflicted, "main", nil) // as each refresh does: sets Problem
	if got, want := ciCell(conflicted), "conflict ops · ✗ core"; got != want {
		t.Errorf("ciCell = %q, want %q", got, want)
	}
	idle := pickerRow{status: statusIdle, prs: conflicted[:1]}
	if got, want := attention(idle), statusRank[statusNeedsYou]; got != want {
		t.Errorf("idle with a conflict: attention = %d, want %d (needs you)", got, want)
	}
}

func TestWithUnread(t *testing.T) {
	tests := []struct {
		status featureStatus
		unread bool
		want   featureStatus
		read   bool
	}{
		{statusIdle, false, statusIdle, false},
		{statusIdle, true, statusUnread, false},
		{statusClosed, true, statusUnread, false},
		{statusWorking, true, statusWorking, true},
		{statusDone, true, statusDone, true},
		{statusNeedsYou, true, statusNeedsYou, true},
	}
	for _, tt := range tests {
		if got, read := withUnread(tt.status, tt.unread); got != tt.want || read != tt.read {
			t.Errorf("withUnread(%s, %v) = %s, %v; want %s, %v", tt.status, tt.unread, got, read, tt.want, tt.read)
		}
	}
}

func TestPickerHelpQuotable(t *testing.T) {
	if strings.Contains(pickerHelp, "'") {
		t.Error("pickerHelp has a single quote: it's passed to the shell inside them")
	}
}
