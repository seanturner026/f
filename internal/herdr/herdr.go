// Package herdr drives Herdr workspaces through its CLI (JSON over its socket API).
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/seanturner026/f/internal/agent"
	"github.com/seanturner026/f/internal/shell"
)

// Runner runs a command in dir and returns trimmed stdout.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) (string, error)
}

// ErrUnavailable means Herdr isn't installed or its server isn't running.
var ErrUnavailable = errors.New("herdr unavailable")

// Inside reports whether the current process runs in Herdr: a pane sets
// HERDR_ENV; popups and custom commands only get HERDR_SOCKET_PATH; plugin
// panes (the picker) get HERDR_PLUGIN_CONTEXT_JSON.
func Inside() bool {
	return os.Getenv("HERDR_ENV") == "1" || os.Getenv("HERDR_SOCKET_PATH") != "" || os.Getenv("HERDR_PLUGIN_CONTEXT_JSON") != ""
}

// Available reports whether the Herdr server answers.
func Available(ctx context.Context, r Runner) bool {
	_, err := r.Run(ctx, "", "herdr", "status")
	return err == nil
}

// AgentName fits Herdr's agent name rule: [a-z][a-z0-9_-]{0,31}.
func AgentName(feature string) string {
	n := "f-" + strings.ReplaceAll(feature, ".", "-")
	if len(n) > 32 {
		n = n[:32]
	}
	return n
}

func call(ctx context.Context, r Runner, out any, args ...string) error {
	s, err := r.Run(ctx, "", "herdr", args...)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal([]byte(s), out); err != nil {
		return fmt.Errorf("herdr %s: decode: %w", strings.Join(args, " "), err)
	}
	return nil
}

type created struct {
	Result struct {
		Workspace struct {
			ID string `json:"workspace_id"`
		} `json:"workspace"`
		Tab struct {
			ID string `json:"tab_id"`
		} `json:"tab"`
		RootPane struct {
			ID string `json:"pane_id"`
		} `json:"root_pane"`
	} `json:"result"`
}

type workspace struct {
	ID      string `json:"workspace_id"`
	Label   string `json:"label"`
	Focused bool   `json:"focused"`
}

func listWorkspaces(ctx context.Context, r Runner) ([]workspace, error) {
	var resp struct {
		Result struct {
			Workspaces []workspace `json:"workspaces"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "workspace", "list"); err != nil {
		return nil, fmt.Errorf("workspace list: %w", err)
	}
	return resp.Result.Workspaces, nil
}

// FindWorkspace returns the ID of the workspace with label, or "".
func FindWorkspace(ctx context.Context, r Runner, label string) (string, error) {
	workspaces, err := listWorkspaces(ctx, r)
	if err != nil {
		return "", fmt.Errorf("find workspace: %w", err)
	}
	for _, w := range workspaces {
		if w.Label == label {
			return w.ID, nil
		}
	}
	return "", nil
}

// FocusedWorkspace returns the label of the focused workspace (the one under a
// popup), or "".
func FocusedWorkspace(ctx context.Context, r Runner) (string, error) {
	workspaces, err := listWorkspaces(ctx, r)
	if err != nil {
		return "", fmt.Errorf("focused workspace: %w", err)
	}
	for _, w := range workspaces {
		if w.Focused {
			return w.Label, nil
		}
	}
	return "", nil
}

// CloseWorkspace closes the workspace with label, if it exists.
func CloseWorkspace(ctx context.Context, r Runner, label string) error {
	id, err := FindWorkspace(ctx, r, label)
	if err != nil || id == "" {
		return err
	}
	if err := call(ctx, r, nil, "workspace", "close", id); err != nil {
		return fmt.Errorf("close workspace: %w", err)
	}
	return nil
}

// OpenResult says whether OpenWorkspace focused an existing workspace (and
// revived any of its tabs) or created one.
type OpenResult string

const (
	OpenFocused OpenResult = "focused"
	OpenRevived OpenResult = "revived"
	OpenCreated OpenResult = "created"
)

// The PRs tab: each repo's PRs and checks, kept fresh (f prs --watch).
const (
	prsTab     = "prs"
	prsCommand = "f prs --watch"
)

// The runner tab: commands the agent queued, above the shell that runs them (f runner).
const (
	runnerTab     = "runner"
	runnerCommand = "f runner"
	legacyRunner  = "steps" // its name before
)

// Tab keys: cmd+ctrl+<key> focuses the tab (WezTerm → ctrl+alt → `f tab
// <key>`), and each label starts with its key ("a:argocd") as a reminder.
const (
	keyChat   = "c"
	keyNvim   = "v"
	keyPRs    = "p"
	keyRunner = "x"
	keyShell  = "t"
)

// repoKeys are the keys of the first repo tabs, in order; later repos get none.
var repoKeys = []string{"a", "s", "e", "r", "g"}

// tabLabel is "<key>:<name>", or just name without a key.
func tabLabel(key, name string) string {
	if key == "" {
		return name
	}
	return key + ":" + name
}

// splitLabel returns a tab label's key and name ("a:argocd" → "a", "argocd");
// labels from before keys have no key.
func splitLabel(label string) (key, name string) {
	if k, n, ok := strings.Cut(label, ":"); ok && len(k) == 1 {
		return k, n
	}
	return "", label
}

// reviewCommand reviews one repo with tuicr (f review).
func reviewCommand(repo string) string { return "f review " + shell.Quote(repo) }

// OpenWorkspace focuses the workspace labelled label, or creates it in dir with
// tabs: chat (the agent) · nvim · one review tab per repo · prs · runner · shell.
// An existing workspace gets its stopped tabs restarted (ReviveWorkspace).
func OpenWorkspace(ctx context.Context, r Runner, label, dir string, repos []string, chat agent.Command) (OpenResult, error) {
	if id, err := FindWorkspace(ctx, r, label); err != nil {
		return "", err
	} else if id != "" {
		if err := call(ctx, r, nil, "workspace", "focus", id); err != nil {
			return "", fmt.Errorf("focus workspace: %w", err)
		}
		n, err := ReviveWorkspace(ctx, r, id, label, repos, chat)
		if err != nil {
			return "", err
		}
		if n > 0 {
			return OpenRevived, nil
		}
		return OpenFocused, nil
	}

	var resp created
	if err := call(ctx, r, &resp, "workspace", "create", "--cwd", dir, "--label", label, "--focus"); err != nil {
		return "", fmt.Errorf("create workspace: %w", err)
	}
	ws, chatTab, chatPane := resp.Result.Workspace.ID, resp.Result.Tab.ID, resp.Result.RootPane.ID
	if err := call(ctx, r, nil, "tab", "rename", chatTab, tabLabel(keyChat, "chat")); err != nil {
		return "", fmt.Errorf("rename tab: %w", err)
	}
	if err := tabRunning(ctx, r, ws, dir, tabLabel(keyNvim, "nvim"), "nvim"); err != nil {
		return "", err
	}
	for i, repo := range repos {
		key := ""
		if i < len(repoKeys) {
			key = repoKeys[i]
		}
		if err := tabRunning(ctx, r, ws, dir, tabLabel(key, repo), reviewCommand(repo)); err != nil {
			return "", err
		}
	}
	if err := tabRunning(ctx, r, ws, dir, tabLabel(keyPRs, prsTab), prsCommand); err != nil {
		return "", err
	}
	if err := tabRunning(ctx, r, ws, dir, tabLabel(keyRunner, runnerTab), runnerCommand); err != nil {
		return "", err
	}
	if err := call(ctx, r, nil, "tab", "create", "--workspace", ws, "--cwd", dir, "--label", tabLabel(keyShell, "shell")); err != nil {
		return "", fmt.Errorf("create shell tab: %w", err)
	}
	if err := call(ctx, r, nil, "tab", "focus", chatTab); err != nil {
		return "", fmt.Errorf("focus chat tab: %w", err)
	}

	if err := startAgent(ctx, r, label, chatPane, chat); err != nil {
		return "", err
	}
	return OpenCreated, nil
}

// startAgent starts chat in pane, at its shell prompt.
func startAgent(ctx context.Context, r Runner, label, pane string, chat agent.Command) error {
	start := append([]string{"agent", "start", AgentName(label), "--kind", chat.Bin, "--pane", pane, "--"}, chat.Args...)
	if err := call(ctx, r, nil, start...); err != nil {
		// Fall back to typing the command into the pane.
		cmd := chat.Bin + " " + strings.Join(shell.QuoteAll(chat.Args), " ")
		if err2 := call(ctx, r, nil, "pane", "run", pane, cmd); err2 != nil {
			return fmt.Errorf("start %s: %w (fallback: %w)", chat.Bin, err, err2)
		}
	}
	return nil
}

// chatCommand stands for the chat tab's agent in tabCommand.
const chatCommand = "<chat>"

// tabCommand is what a tab of a feature with repos runs, by its label: "" for
// the shell tab and tabs f doesn't know; the chat tab is chatCommand.
func tabCommand(label string, repos []string) string {
	_, name := splitLabel(label)
	switch {
	case name == "chat":
		return chatCommand
	case name == "nvim":
		return "nvim"
	case name == prsTab:
		return prsCommand
	case name == runnerTab:
		return runnerCommand
	case slices.Contains(repos, name):
		return reviewCommand(name)
	}
	return ""
}

type pane struct {
	ID  string `json:"pane_id"`
	Tab string `json:"tab_id"`
}

// atShell reports whether nothing runs in pane but its shell.
func atShell(ctx context.Context, r Runner, pane string) (bool, error) {
	var resp struct {
		Result struct {
			Info struct {
				Foreground int `json:"foreground_process_group_id"`
				Shell      int `json:"shell_pid"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "pane", "process-info", "--pane", pane); err != nil {
		return false, fmt.Errorf("process info: %w", err)
	}
	return resp.Result.Info.Shell != 0 && resp.Result.Info.Foreground == resp.Result.Info.Shell, nil
}

// StopAgent ends what runs in pane's foreground (its agent) with SIGTERM,
// leaving the pane at its shell; the session resumes with --continue.
func StopAgent(ctx context.Context, r Runner, pane string) error {
	var resp struct {
		Result struct {
			Info struct {
				Foreground int `json:"foreground_process_group_id"`
				Shell      int `json:"shell_pid"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "pane", "process-info", "--pane", pane); err != nil {
		return fmt.Errorf("process info: %w", err)
	}
	fg := resp.Result.Info.Foreground
	if fg <= 0 || fg == resp.Result.Info.Shell {
		return nil // already at the shell
	}
	if err := syscall.Kill(-fg, syscall.SIGTERM); err != nil {
		return fmt.Errorf("stop agent: %w", err)
	}
	return nil
}

// ReviveWorkspace restarts what f's tabs run (the chat agent, nvim, review,
// prs) in workspace ws wherever the tab is back at a bare shell, e.g. after
// Herdr restored its layout on restart. Split tabs, the shell tab, and tabs f
// doesn't know are left alone. Returns how many tabs it restarted.
func ReviveWorkspace(ctx context.Context, r Runner, ws, label string, repos []string, chat agent.Command) (int, error) {
	tabs, err := listTabs(ctx, r, ws)
	if err != nil {
		return 0, err
	}
	var resp struct {
		Result struct {
			Panes []pane `json:"panes"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "pane", "list", "--workspace", ws); err != nil {
		return 0, fmt.Errorf("list panes: %w", err)
	}
	panes := map[string][]string{} // tab → panes
	for _, p := range resp.Result.Panes {
		panes[p.Tab] = append(panes[p.Tab], p.ID)
	}
	n := 0
	for _, t := range tabs {
		cmd := tabCommand(t.Label, repos)
		if cmd == runnerCommand {
			panes[t.ID] = panes[t.ID][:1] // the list; f runner restarts the shell below it
		}
		if cmd == "" || len(panes[t.ID]) != 1 {
			continue
		}
		p := panes[t.ID][0]
		idle, err := atShell(ctx, r, p)
		if err != nil {
			return n, err
		}
		if !idle {
			continue
		}
		if cmd == chatCommand {
			err = startAgent(ctx, r, label, p, chat)
		} else if err = call(ctx, r, nil, "pane", "run", p, cmd); err != nil {
			err = fmt.Errorf("start %s tab: %w", t.Label, err)
		}
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// AddRunnerTab adds the runner tab to workspace ws if it has none (workspaces
// from before it), before the shell tab. Reports whether it added one.
func AddRunnerTab(ctx context.Context, r Runner, c Caller, ws, dir string) (bool, error) {
	tabs, err := listTabs(ctx, r, ws)
	if err != nil {
		return false, err
	}
	for _, t := range tabs {
		switch _, name := splitLabel(t.Label); name {
		case runnerTab:
			return false, nil
		case legacyRunner:
			if err := call(ctx, r, nil, "tab", "close", t.ID); err != nil {
				return false, fmt.Errorf("close %s tab: %w", t.Label, err)
			}
		}
	}
	tabs = slices.DeleteFunc(tabs, func(t tab) bool { _, name := splitLabel(t.Label); return name == legacyRunner })
	id, err := tabRunningID(ctx, r, ws, dir, tabLabel(keyRunner, runnerTab), runnerCommand)
	if err != nil {
		return false, err
	}
	for i, t := range tabs {
		if _, name := splitLabel(t.Label); name == "shell" {
			if err := c.Call(ctx, "tab.move", map[string]any{"tab_id": id, "insert_index": i}, nil); err != nil {
				return true, fmt.Errorf("move runner tab: %w", err)
			}
			break
		}
	}
	return true, nil
}

// SplitPane splits pane, opening a shell below it in dir; pane keeps ratio of
// the height. Returns the new pane.
func SplitPane(ctx context.Context, r Runner, pane, dir string, ratio float64) (string, error) {
	var resp struct {
		Result struct {
			Pane struct {
				ID string `json:"pane_id"`
			} `json:"pane"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "pane", "split", "--pane", pane, "--direction", "down",
		"--ratio", strconv.FormatFloat(ratio, 'f', 2, 64), "--cwd", dir); err != nil {
		return "", fmt.Errorf("split pane: %w", err)
	}
	return resp.Result.Pane.ID, nil
}

// TabPanes are the panes of tab, in Herdr's order.
func TabPanes(ctx context.Context, r Runner, ws, tab string) ([]string, error) {
	var resp struct {
		Result struct {
			Panes []pane `json:"panes"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "pane", "list", "--workspace", ws); err != nil {
		return nil, fmt.Errorf("list panes: %w", err)
	}
	var ids []string
	for _, p := range resp.Result.Panes {
		if p.Tab == tab {
			ids = append(ids, p.ID)
		}
	}
	return ids, nil
}

// PaneTab is the tab pane is in, or "" if there's no such pane.
func PaneTab(ctx context.Context, r Runner, pane string) string {
	var resp struct {
		Result struct {
			Pane struct {
				Tab string `json:"tab_id"`
			} `json:"pane"`
		} `json:"result"`
	}
	if call(ctx, r, &resp, "pane", "get", pane) != nil {
		return ""
	}
	return resp.Result.Pane.Tab
}

// RunInPane types cmd into pane's shell and presses enter.
func RunInPane(ctx context.Context, r Runner, pane, cmd string) error {
	if err := call(ctx, r, nil, "pane", "run", pane, cmd); err != nil {
		return fmt.Errorf("run in pane: %w", err)
	}
	return nil
}

// FeatureWorkspaces returns the IDs of open workspaces labelled with one of
// names, keyed by label.
func FeatureWorkspaces(ctx context.Context, r Runner, names []string) (map[string]string, error) {
	workspaces, err := listWorkspaces(ctx, r)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, w := range workspaces {
		if slices.Contains(names, w.Label) {
			out[w.Label] = w.ID
		}
	}
	return out, nil
}

// AddRepoTab adds a review tab for repo to the workspace labelled label, if it
// exists, placed after the other repo tabs: before the prs or shell tab (or
// last if there's neither).
func AddRepoTab(ctx context.Context, r Runner, c Caller, label, dir, repo string) (bool, error) {
	ws, err := FindWorkspace(ctx, r, label)
	if err != nil || ws == "" {
		return false, err
	}
	tabs, err := listTabs(ctx, r, ws)
	if err != nil {
		return true, err
	}
	used := map[string]bool{}
	for _, t := range tabs {
		k, _ := splitLabel(t.Label)
		used[k] = true
	}
	key := ""
	for _, k := range repoKeys {
		if !used[k] {
			key = k
			break
		}
	}
	tabID, err := tabRunningID(ctx, r, ws, dir, tabLabel(key, repo), reviewCommand(repo))
	if err != nil {
		return true, err
	}
	for i, t := range tabs {
		if _, name := splitLabel(t.Label); name == prsTab || name == "shell" {
			if err := c.Call(ctx, "tab.move", map[string]any{"tab_id": tabID, "insert_index": i}, nil); err != nil {
				return true, fmt.Errorf("move %s tab: %w", repo, err)
			}
			break
		}
	}
	return true, nil
}

type tab struct {
	ID    string `json:"tab_id"`
	Label string `json:"label"`
}

func listTabs(ctx context.Context, r Runner, ws string) ([]tab, error) {
	var list struct {
		Result struct {
			Tabs []tab `json:"tabs"`
		} `json:"result"`
	}
	if err := call(ctx, r, &list, "tab", "list", "--workspace", ws); err != nil {
		return nil, fmt.Errorf("list tabs: %w", err)
	}
	return list.Result.Tabs, nil
}

// tabRunning creates a tab labelled tabLabel in workspace ws and runs cmd in it.
func tabRunning(ctx context.Context, r Runner, ws, dir, tabLabel, cmd string) error {
	_, err := tabRunningID(ctx, r, ws, dir, tabLabel, cmd)
	return err
}

func tabRunningID(ctx context.Context, r Runner, ws, dir, tabLabel, cmd string) (string, error) {
	var tab created
	if err := call(ctx, r, &tab, "tab", "create", "--workspace", ws, "--cwd", dir, "--label", tabLabel); err != nil {
		return "", fmt.Errorf("create %s tab: %w", tabLabel, err)
	}
	if err := call(ctx, r, nil, "pane", "run", tab.Result.RootPane.ID, cmd); err != nil {
		return "", fmt.Errorf("start %s tab: %w", tabLabel, err)
	}
	return tab.Result.Tab.ID, nil
}

// AgentStatus is a Herdr agent's lifecycle state.
type AgentStatus string

const (
	AgentWorking AgentStatus = "working" // running a turn
	AgentBlocked AgentStatus = "blocked" // waiting at an approval or question
	AgentDone    AgentStatus = "done"    // finished a turn you haven't looked at
	AgentIdle    AgentStatus = "idle"    // ready for input, already seen
	AgentUnknown AgentStatus = "unknown"
)

// Agent is a running Claude Code in a Herdr pane.
type Agent struct {
	Pane   string
	Status AgentStatus
	Cwd    string
}

// ChatAgents lists running Claude Code agents.
func ChatAgents(ctx context.Context, r Runner) ([]Agent, error) {
	var resp struct {
		Result struct {
			Agents []struct {
				Agent  string      `json:"agent"`
				Status AgentStatus `json:"agent_status"`
				Cwd    string      `json:"cwd"`
				Pane   string      `json:"pane_id"`
			} `json:"agents"`
		} `json:"result"`
	}
	if err := call(ctx, r, &resp, "agent", "list"); err != nil {
		return nil, fmt.Errorf("agent list: %w", err)
	}
	var out []Agent
	for _, a := range resp.Result.Agents {
		if a.Agent == agent.Claude {
			out = append(out, Agent{Pane: a.Pane, Status: a.Status, Cwd: a.Cwd})
		}
	}
	return out, nil
}

// AgentStatuses returns the status of each running chat agent, keyed by its cwd.
func AgentStatuses(ctx context.Context, r Runner) (map[string]AgentStatus, error) {
	agents, err := ChatAgents(ctx, r)
	if err != nil {
		return nil, err
	}
	out := map[string]AgentStatus{}
	for _, a := range agents {
		out[a.Cwd] = a.Status
	}
	return out, nil
}

// ErrNoAgent means no chat agent is running in the given directory.
var ErrNoAgent = errors.New("no agent running there")

// PromptAgent submits text to the agent running in dir (found by cwd, since
// Herdr agent names are dropped when it restarts).
func PromptAgent(ctx context.Context, r Runner, dir, text string) error {
	agents, err := ChatAgents(ctx, r)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.Cwd == dir {
			if err := call(ctx, r, nil, "agent", "prompt", a.Pane, text); err != nil {
				return fmt.Errorf("prompt agent: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("%s: %w", dir, ErrNoAgent)
}

// legacyNames finds tabs by name in workspaces made before tab keys.
var legacyNames = map[string]string{keyChat: "chat", keyNvim: "nvim", keyPRs: prsTab, keyShell: "shell"}

// FocusTab focuses the focused workspace's tab for key: the tab labelled
// "<key>:…". Older workspaces without keys: by name, or for a repo key the
// nth tab that isn't chat/nvim/prs/shell. A missing tab is a no-op.
func FocusTab(ctx context.Context, r Runner, key string) error {
	workspaces, err := listWorkspaces(ctx, r)
	if err != nil {
		return err
	}
	ws := ""
	for _, w := range workspaces {
		if w.Focused {
			ws = w.ID
		}
	}
	if ws == "" {
		return nil
	}
	tabs, err := listTabs(ctx, r, ws)
	if err != nil {
		return err
	}
	if id := findTab(tabs, key); id != "" {
		return call(ctx, r, nil, "tab", "focus", id)
	}
	return nil
}

// BackToChat focuses the chat tab of the workspace f runs in, if f runs in
// its shell tab: leaving for another feature shouldn't leave this one there.
func BackToChat(ctx context.Context, r Runner) error {
	ws, here := os.Getenv("HERDR_WORKSPACE_ID"), os.Getenv("HERDR_TAB_ID")
	if ws == "" || here == "" {
		return nil
	}
	tabs, err := listTabs(ctx, r, ws)
	if err != nil {
		return err
	}
	if findTab(tabs, keyShell) != here {
		return nil
	}
	if id := findTab(tabs, keyChat); id != "" {
		return call(ctx, r, nil, "tab", "focus", id)
	}
	return nil
}

func findTab(tabs []tab, key string) string {
	keyed := false
	for _, t := range tabs {
		k, _ := splitLabel(t.Label)
		if k == key {
			return t.ID
		}
		keyed = keyed || k != ""
	}
	if keyed {
		return "" // a workspace with keys just has no such tab
	}
	if name, ok := legacyNames[key]; ok {
		for _, t := range tabs {
			if t.Label == name {
				return t.ID
			}
		}
		return ""
	}
	n := slices.Index(repoKeys, key) + 1 // 0: not a repo key
	roles := slices.Collect(maps.Values(legacyNames))
	for _, t := range tabs {
		if slices.Contains(roles, t.Label) {
			continue
		}
		if n--; n == 0 {
			return t.ID
		}
	}
	return ""
}

// OpenPicker opens f's picker popup (the f plugin's "picker" pane). If Herdr
// says a popup is already open but none is showing (e.g. orphaned by a client
// reload), it closes that one and opens the picker again.
func OpenPicker(ctx context.Context, r Runner, c Caller) error {
	open := func() error {
		_, err := r.Run(ctx, "", "herdr", "plugin", "pane", "open", "--plugin", "f", "--entrypoint", "picker")
		return err
	}
	if err := open(); err == nil {
		return nil
	}
	if err := c.Call(ctx, "popup.close", map[string]any{}, nil); err != nil {
		return fmt.Errorf("close stale popup: %w", err)
	}
	return open()
}
