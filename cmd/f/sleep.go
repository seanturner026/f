package main

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/herdr"
)

// maxLiveAgents is how many chat agents stay running: opening a feature puts
// the least recently opened idle ones beyond it to sleep. Each idle Claude Code
// keeps timers and connections going, and Herdr redraws its pane.
const maxLiveAgents = 6

// errBusy means the agent is working or waiting on you: it isn't put to sleep.
var errBusy = errors.New("its agent is busy")

// sleepable reports whether an agent can be stopped without losing anything
// you'd want to see: idle, not mid-turn, not waiting on you, not unread.
func sleepable(s herdr.AgentStatus) bool {
	return s == herdr.AgentIdle || s == herdr.AgentUnknown
}

// sleepAgent stops the feature's chat agent (ctrl-z in the picker); opening the
// feature resumes it (--continue).
func sleepAgent(ctx context.Context, d deps, name string) error {
	agents, err := herdr.ChatAgents(ctx, d.run)
	if err != nil {
		return err
	}
	dir := feature.Dir(d.layout, name)
	for _, a := range agents {
		if a.Cwd != dir {
			continue
		}
		if !sleepable(a.Status) {
			return errBusy
		}
		return herdr.StopAgent(ctx, d.run, a.Pane)
	}
	return nil // already asleep
}

// sleepOldAgents puts idle agents to sleep, least recently opened first, until
// at most maxLiveAgents run. keep (the feature you just opened) stays up.
func sleepOldAgents(ctx context.Context, d deps, keep string) {
	agents, err := herdr.ChatAgents(ctx, d.run)
	if err != nil || len(agents) <= maxLiveAgents {
		return
	}
	type live struct {
		pane   string
		status herdr.AgentStatus
		opened int64
	}
	byDir := map[string]string{}
	for _, name := range feature.List(d.layout) {
		byDir[feature.Dir(d.layout, name)] = name
	}
	var candidates []live
	for _, a := range agents {
		name, ok := byDir[a.Cwd]
		if !ok || name == keep || !sleepable(a.Status) {
			continue
		}
		state, _ := feature.LoadState(d.layout, name)
		candidates = append(candidates, live{a.Pane, a.Status, state.Opened.Unix()})
	}
	slices.SortFunc(candidates, func(a, b live) int { return cmp.Compare(a.opened, b.opened) })
	for _, c := range candidates[:min(len(candidates), len(agents)-maxLiveAgents)] {
		_ = herdr.StopAgent(ctx, d.run, c.pane)
	}
}
