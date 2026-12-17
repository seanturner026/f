package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/herdr"
	"github.com/seanturner026/f/internal/model"
	"github.com/seanturner026/f/internal/tracing"
)

// featureStatus is what the picker shows for a feature's agent.
type featureStatus string

const (
	statusNeedsYou featureStatus = "needs you" // the agent asked a question / wants approval
	statusUnread   featureStatus = "unread"    // marked with ctrl-u
	statusDone     featureStatus = "done"      // the agent finished a turn you haven't seen
	statusWorking  featureStatus = "working"
	statusIdle     featureStatus = "idle"
	statusClosed   featureStatus = "asleep" // no agent running: opening it resumes the session
)

// statusRank orders the picker: what needs you first.
var statusRank = map[featureStatus]int{statusNeedsYou: 0, statusUnread: 0, statusDone: 1, statusWorking: 2, statusIdle: 3, statusClosed: 4}

var statusStyle = map[featureStatus]func(string) string{
	statusNeedsYou: func(s string) string { return color("33", s) }, // yellow
	statusUnread:   green,
	statusDone:     green,
	statusWorking:  func(s string) string { return color("36", s) }, // cyan
	statusIdle:     dim,
	statusClosed:   dim,
}

func toFeatureStatus(s herdr.AgentStatus, running bool) featureStatus {
	switch {
	case !running:
		return statusClosed
	case s == herdr.AgentBlocked:
		return statusNeedsYou
	case s == herdr.AgentDone:
		return statusDone
	case s == herdr.AgentWorking:
		return statusWorking
	default:
		return statusIdle
	}
}

var ciStyle = map[model.CIState]func(string) string{
	model.CINone:    dim,
	model.CIPassing: green,
	model.CIPending: func(s string) string { return color("36", s) }, // cyan
	model.CIFailing: red,
}

type pickerRow struct {
	name    string
	current bool // the workspace you're in (under the popup)
	status  featureStatus
	shelf   feature.Shelf
	prs     []model.PR
	plan    model.Plan
}

// pickerRows gathers each feature's agent status and whether it's the current
// workspace (from Herdr, if available) and saved PRs and plan, ordered by what
// needs attention.
func pickerRows(ctx context.Context, d deps) []pickerRow {
	// If Herdr isn't up these fail: every feature reads "closed", none current.
	var agents map[string]herdr.AgentStatus
	current := ""
	if !d.noHerdr {
		agents, _ = herdr.AgentStatuses(ctx, d.run)
		current, _ = herdr.FocusedWorkspace(ctx, d.run)
	}
	var rows []pickerRow
	for _, name := range feature.List(d.layout) {
		s, running := agents[feature.Dir(d.layout, name)]
		state, _ := feature.LoadState(d.layout, name)
		status, read := withUnread(toFeatureStatus(s, running), state.Unread)
		if read {
			_ = feature.MarkRead(d.layout, name)
		}
		rows = append(rows, pickerRow{
			name: name, current: name == current, status: status, shelf: state.Shelf,
			prs: state.AllPRs(), plan: state.Plan,
		})
	}
	// Sections: active, awaiting review, backlog. Within each, the workspace you're in
	// first (where you are), then what needs you.
	sort.SliceStable(rows, func(i, j int) bool {
		if si, sj := rows[i].section(), rows[j].section(); si != sj {
			return si < sj
		}
		if rows[i].current != rows[j].current {
			return rows[i].current
		}
		return attention(rows[i]) < attention(rows[j])
	})
	return rows
}

// sections are the picker's shelves, top to bottom; each but the first is
// titled by a divider, shown only while it has features.
var sections = []feature.Shelf{feature.ShelfNone, feature.ShelfReview, feature.ShelfBacklog}

var sectionTitle = map[feature.Shelf]string{
	feature.ShelfReview:  "awaiting review",
	feature.ShelfBacklog: "backlog",
}

func (r pickerRow) section() int { return slices.Index(sections, r.shelf) }

// withUnread shows a ctrl-u mark as "unread" while the agent is idle or
// closed. Any live status wins and means you've been back: read clears it.
func withUnread(s featureStatus, unread bool) (shown featureStatus, read bool) {
	switch {
	case !unread:
		return s, false
	case s == statusIdle || s == statusClosed:
		return statusUnread, false
	}
	return s, true
}

// ciCell is the CI column: PRs that won't reach trunk and merge conflicts
// first (CI can't help them), then CI.
func ciCell(prs []model.PR) string {
	var parts []string
	if off := model.OffTrunk(prs); len(off) > 0 {
		parts = append(parts, "off trunk "+strings.Join(off, ", "))
	}
	if conflicts := model.Conflicts(prs); len(conflicts) > 0 {
		parts = append(parts, "conflict "+strings.Join(conflicts, ", "))
	}
	if ci := model.CISummary(prs); ci != "" {
		parts = append(parts, ci)
	}
	return strings.Join(parts, " · ")
}

// prProblems reports whether any PR has a problem CI can't tell you about
// (off trunk, conflicting): each refresh sets PR.Problem.
func prProblems(prs []model.PR) bool {
	return slices.ContainsFunc(prs, func(p model.PR) bool { return p.Problem != "" })
}

// attention ranks a row: lower needs you sooner. Failing CI and merge
// conflicts count as much as the agent asking you something.
func attention(r pickerRow) int {
	rank := statusRank[r.status]
	if state, _ := model.CI(r.prs); state == model.CIFailing || prProblems(r.prs) {
		rank = min(rank, statusRank[statusNeedsYou])
	}
	return rank
}

// pickerKeys are the picker's keys besides ⏎ (open) and ctrl-n (new).
const pickerKeys = "ctrl-x,ctrl-u,ctrl-r,ctrl-l,ctrl-z,ctrl-o,ctrl-y,ctrl-s,ctrl-t"

// pickerHelp is the side panel ? (or ctrl-/) toggles. No single quotes: it's
// passed to the shell inside them.
const pickerHelp = `keys

⏎       open
ctrl-n  new: type its name first
ctrl-x  remove (f restore undoes)
ctrl-u  mark unread / read
ctrl-r  move to awaiting review / back
ctrl-l  move to the backlog / back
ctrl-z  put its agent to sleep
ctrl-o  open its PRs in the browser
ctrl-y  copy its open PRs
ctrl-s  sync in the background
ctrl-t  trash: restore a feature
esc     close

? or ctrl-/ hides this`

// pickFeature is the control center: features ordered by what needs you.
// ENTER returns the chosen feature; ctrl-n returns the typed name with create
// set. The other keys act on the highlighted feature, then the picker reopens
// with a status line.
func pickFeature(ctx context.Context, d deps) (name string, create bool, err error) {
	msg := ""
	var removed []string
	// Closing a workspace can move Herdr's focus and take the popup with it.
	defer func() {
		if len(removed) > 0 && !d.noHerdr {
			startDetached(ctx, append([]string{"close-workspaces"}, removed...)...)
		}
	}()
	for {
		rows := pickerRows(ctx, d)
		if len(rows) == 0 {
			if msg != "" {
				fmt.Println(msg)
			}
			return "", false, nil
		}
		titles, lines := pickerTable(rows)
		header := []string{dim("⏎ open · ? keys"), "", titles}
		if msg != "" {
			header = append([]string{msg}, header...)
		}
		// Full-screen (fast in Herdr's popup); ctrl-space closes it, like it opened.
		// The cursor starts on the top row: the feature you're in. ctrl-n's
		// become prints the query even when it matches no feature.
		_, wait := tracing.Start(ctx, "picker wait") // you choosing, not f working
		out, err := runFzf(lines, "--ansi", "--delimiter=\t", "--with-nth=2..",
			"--expect="+pickerKeys, "--bind=ctrl-space:abort", `--bind=ctrl-n:become(printf 'ctrl-n\n%s\n' {q})`,
			"--preview=printf '%s' '"+pickerHelp+"'", "--preview-window=right,36,hidden,border-left",
			"--bind=?:toggle-preview,ctrl-/:toggle-preview",
			"--no-hscroll", "--bind=change:first", "--prompt=feature> ", "--header="+strings.Join(header, "\n"))
		wait.End()
		if err != nil || len(out) == 0 {
			return "", false, err
		}
		key, name := out[0], ""
		if len(out) > 1 {
			name, _, _ = strings.Cut(out[1], "\t")
		}
		if key == "" {
			if name == "" {
				continue // a section divider
			}
			return name, false, nil
		}
		if key == "ctrl-n" {
			if name = strings.TrimSpace(name); name == "" {
				msg = red("type the new feature's name, then ctrl-n")
				continue
			}
			return name, true, nil
		}
		if name == "" && key != "ctrl-t" {
			continue
		}
		msg = pickerAction(ctx, d, key, name)
		if key == "ctrl-x" {
			removed = append(removed, name)
		}
	}
}

// toggleShelf moves the feature onto shelf or back to the active features.
func toggleShelf(d deps, name string, shelf feature.Shelf) string {
	now, err := feature.ToggleShelf(d.layout, name, shelf)
	switch {
	case err != nil:
		return red(err.Error())
	case now == shelf:
		return "moved " + name + " to " + sectionTitle[shelf]
	}
	return "moved " + name + " out of " + sectionTitle[shelf]
}

// pickerAction runs a picker key on feature name and returns a status line.
func pickerAction(ctx context.Context, d deps, key, name string) string {
	state, _ := feature.LoadState(d.layout, name)
	switch key {
	case "ctrl-x":
		return removeFeature(ctx, d, name)
	case "ctrl-u":
		unread, err := feature.ToggleUnread(d.layout, name)
		switch {
		case err != nil:
			return red(err.Error())
		case unread:
			return "marked " + name + " unread"
		}
		return "marked " + name + " read"
	case "ctrl-r":
		return toggleShelf(d, name, feature.ShelfReview)
	case "ctrl-l":
		return toggleShelf(d, name, feature.ShelfBacklog)
	case "ctrl-z":
		switch err := sleepAgent(ctx, d, name); {
		case errors.Is(err, errBusy):
			return name + ": " + err.Error() + ", not put to sleep"
		case err != nil:
			return red(err.Error())
		}
		return "put " + name + " to sleep (⏎ resumes it)"
	case "ctrl-o":
		n, err := openPRs(state.PRs)
		switch {
		case err != nil:
			return red(err.Error())
		case n == 0:
			return name + ": no open PRs"
		}
		return fmt.Sprintf("opened %d PR(s) of %s", n, name)
	case "ctrl-y":
		_, n, err := copyPRsQuietly(state.PRs)
		switch {
		case err != nil:
			return red(err.Error())
		case n == 0:
			return name + ": no open PRs"
		}
		return fmt.Sprintf("copied %d PR(s) of %s", n, name)
	case "ctrl-s":
		syncInBackground(ctx, name)
		return "syncing " + name + " in the background"
	case "ctrl-t":
		return restoreFromTrash(ctx, d)
	}
	return ""
}

// restoreFromTrash lets you pick a removed feature and restores it (with its
// beads issue reopened); it then shows up in the picker.
func restoreFromTrash(ctx context.Context, d deps) string {
	trash := feature.Trash(d.layout)
	if len(trash) == 0 {
		return "trash is empty"
	}
	items := make([]string, len(trash))
	for i, t := range trash {
		items[i] = t.Name + "\t" + t.Name + "  " + dim("removed "+feature.TrashAge(t))
	}
	out, err := runFzf(items, "--ansi", "--delimiter=\t", "--with-nth=2..", "--prompt=restore> ",
		"--header=⏎ restore · esc back", "--bind=ctrl-space:abort")
	if err != nil || len(out) == 0 {
		return ""
	}
	name, _, _ := strings.Cut(out[0], "\t")
	if err := restoreFeature(ctx, d, name); err != nil {
		return red(err.Error())
	}
	return green("restored " + name)
}

// pickerColumn is a column of the picker table, in display order.
type pickerColumn int

const (
	colFeature pickerColumn = iota
	colAgent
	colCI
	colPRs
	colPlan
	numColumns
)

var columnTitle = [numColumns]string{colFeature: "FEATURE", colAgent: "AGENT", colCI: "CI", colPRs: "PRS", colPlan: "PLAN"}

const (
	currentMark = "● " // marks the workspace you're in
	noValue     = "—"
)

// pickerTable renders rows as aligned columns: the title line (for fzf's
// header) and one line per row, each prefixed with the feature name and a tab
// (hidden by --with-nth; it's what the picker returns). A divider line with no
// name starts each section after the first.
func pickerTable(rows []pickerRow) (string, []string) {
	cells := make([][numColumns]string, len(rows))
	var width [numColumns]int
	for c, t := range columnTitle {
		width[c] = len(t)
	}
	for i, r := range rows {
		cells[i] = [numColumns]string{
			colFeature: r.name,
			colAgent:   string(r.status),
			colCI:      orNone(ciCell(r.prs)),
			colPRs:     orNone(model.PRSummary(r.prs)),
			colPlan:    orNone(model.PlanSummary(r.plan)),
		}
		for c, s := range cells[i] {
			width[c] = max(width[c], utf8.RuneCountInString(s))
		}
	}
	// pad pads before styling, so escape codes don't break alignment; the last
	// column isn't padded.
	pad := func(c pickerColumn, s string) string {
		if c == numColumns-1 {
			return s
		}
		return s + strings.Repeat(" ", width[c]-utf8.RuneCountInString(s)+2)
	}

	var titles strings.Builder
	titles.WriteString("  ")
	for c, t := range columnTitle {
		titles.WriteString(pad(pickerColumn(c), t))
	}

	lines := make([]string, 0, len(rows)+1)
	for i, r := range rows {
		if r.shelf != feature.ShelfNone && (i == 0 || rows[i-1].shelf != r.shelf) {
			lines = append(lines, "\t"+dim("── "+sectionTitle[r.shelf]+" "+strings.Repeat("─", 40)))
		}
		mark := "  "
		if r.current {
			mark = green(currentMark)
		}
		ci, _ := model.CI(r.prs)
		style := [numColumns]func(string) string{
			colFeature: bold,
			colAgent:   statusStyle[r.status],
			colCI:      ciStyle[ci],
			colPRs:     func(s string) string { return s },
			colPlan:    dim,
		}
		if prProblems(r.prs) {
			style[colCI] = red
		}
		var b strings.Builder
		b.WriteString(r.name + "\t" + mark)
		for c, s := range cells[i] {
			if s == noValue {
				b.WriteString(dim(pad(pickerColumn(c), s)))
			} else {
				b.WriteString(style[c](pad(pickerColumn(c), s)))
			}
		}
		lines = append(lines, b.String())
	}
	return dim(titles.String()), lines
}

func orNone(s string) string {
	if s == "" {
		return noValue
	}
	return s
}

// removeFeature moves a feature to the trash without asking (f restore brings
// it back); `f finish-remove` does the slow rest detached. Returns a status line.
func removeFeature(ctx context.Context, d deps, name string) string {
	args := finishRemoveArgs(d, name) // reads the feature's files before they move
	dir, err := feature.Remove(d.layout, name)
	if err != nil {
		return red(err.Error())
	}
	startDetached(ctx, append(args, "--dir", dir)...)
	return green("removed "+name) + dim(" (f restore "+name+" within 14 days)")
}
