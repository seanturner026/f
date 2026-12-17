package feature

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Steps are commands the agent queued for you to run (f runner add), in the
// runner tab: each goes to your shell there with a key, and its result back to
// the agent with your next prompt. Stored in .context/runner.json.
type Steps struct {
	NextID int    `json:"next_id"`
	List   []Step `json:"steps"`
}

// Step is one command for the runner's shell.
type Step struct {
	ID  int    `json:"id"`
	Cmd string `json:"cmd"`
	Why string `json:"why,omitempty"`
	// EditedFrom is the agent's command, when you changed it before running it.
	EditedFrom string     `json:"edited_from,omitempty"`
	Status     StepStatus `json:"status,omitempty"`
	Run        *StepRun   `json:"run,omitempty"` // the last run
}

// StepStatus is where a step stands.
type StepStatus string

const (
	StepPending StepStatus = ""
	StepDone    StepStatus = "done" // exited 0
	StepFailed  StepStatus = "failed"
	StepSkipped StepStatus = "skipped"
)

// Open reports whether the step still waits to be run or skipped.
func (s StepStatus) Open() bool { return s == StepPending }

// StepRun is a step's run: its exit code, and its output in Log.
type StepRun struct {
	Exit     int           `json:"exit"`
	Duration time.Duration `json:"duration"`
	At       time.Time     `json:"at"`
	Log      string        `json:"log"`
}

// Add queues a step and returns it.
func (s *Steps) Add(cmd, why string) Step {
	s.NextID++
	st := Step{ID: s.NextID, Cmd: cmd, Why: why}
	s.List = append(s.List, st)
	return st
}

// Get returns the step with id, or nil.
func (s *Steps) Get(id int) *Step {
	if i := slices.IndexFunc(s.List, func(st Step) bool { return st.ID == id }); i >= 0 {
		return &s.List[i]
	}
	return nil
}

// Edit replaces a step's command, keeping the agent's original in EditedFrom.
func (st *Step) Edit(cmd string) {
	if cmd == st.Cmd {
		return
	}
	if st.EditedFrom == "" {
		st.EditedFrom = st.Cmd
	} else if cmd == st.EditedFrom {
		st.EditedFrom = "" // edited back
	}
	st.Cmd = cmd
}

// Finish records a run of the step.
func (st *Step) Finish(run StepRun) {
	st.Run = &run
	st.Status = StepDone
	if run.Exit != 0 {
		st.Status = StepFailed
	}
}

// StepsPath is the feature's runner queue.
func StepsPath(l Layout, name string) string {
	return filepath.Join(Dir(l, name), ContextDir, "runner.json")
}

// RunnerDir holds the runner shell's recording and each step's output.
func RunnerDir(l Layout, name string) string {
	return filepath.Join(Dir(l, name), ContextDir, "runner")
}

// StepLogPath is a step's output, cut from the runner shell's recording.
func StepLogPath(l Layout, name string, id int) string {
	return filepath.Join(RunnerDir(l, name), fmt.Sprintf("%d.log", id))
}

// LoadSteps reads the feature's steps; a missing file is none.
func LoadSteps(l Layout, name string) (Steps, error) {
	var s Steps
	raw, err := os.ReadFile(StepsPath(l, name))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("load steps: %w", err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("load steps: %w", err)
	}
	return s, nil
}

// UpdateSteps changes the feature's steps under a lock: the agent adds steps
// while the runner tab records runs.
func UpdateSteps(l Layout, name string, fn func(*Steps) error) (Steps, error) {
	unlock, err := lockFile(StepsPath(l, name)+".lock", true)
	if err != nil {
		return Steps{}, err
	}
	defer unlock()
	s, err := LoadSteps(l, name)
	if err != nil {
		return s, err
	}
	if err := fn(&s); err != nil {
		return s, err
	}
	return s, writeJSON(StepsPath(l, name), s)
}

// ClearSteps drops every step and its log; ids keep counting up, so a note
// about an old step can't be mistaken for a new one.
func ClearSteps(l Layout, name string) error {
	_, err := UpdateSteps(l, name, func(s *Steps) error {
		s.List = nil
		return nil
	})
	if err != nil {
		return err
	}
	logs, _ := filepath.Glob(filepath.Join(RunnerDir(l, name), "[0-9]*.log"))
	for _, f := range logs {
		_ = os.Remove(f)
	}
	return nil
}
