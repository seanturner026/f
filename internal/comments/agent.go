package comments

import (
	"context"
	"fmt"
	"strings"

	"github.com/seanturner026/f/internal/herdr"
)

// Runner runs external commands.
type Runner interface {
	Run(ctx context.Context, dir, name string, args ...string) (string, error)
}

// Agent is who the comments go to. Prompt returns nil only once text was submitted.
type Agent interface {
	Prompt(ctx context.Context, text string) error
}

// HerdrTUI is the agent running in Dir, in Herdr TUI.
type HerdrTUI struct {
	Run Runner
	Dir string
}

func (a HerdrTUI) Prompt(ctx context.Context, text string) error {
	return herdr.PromptAgent(ctx, a.Run, a.Dir, text)
}

// HerdrApp is the program in the Herdr app's terminal named Terminal.
type HerdrApp struct {
	Run      Runner
	Terminal string
}

func (a HerdrApp) Prompt(ctx context.Context, text string) error {
	if _, err := a.Run.Run(ctx, "", "hc", "send", "--", a.Terminal, text); err != nil {
		// The runner's error repeats the command, so the whole message too.
		return fmt.Errorf("prompt agent: %s", strings.Replace(err.Error(), text, "…", 1))
	}
	return nil
}
