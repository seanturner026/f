// Command f creates and manages multi-repo feature workspaces:
// git worktrees + a generated AGENTS.md + the agent (in a Herdr workspace when inside Herdr).
package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
	"go.opentelemetry.io/otel/attribute"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/herdr"
	"github.com/seanturner026/f/internal/tracing"
)

// sinceFlag bounds f trace to recent spans.
var sinceFlag = &cli.DurationFlag{Name: "since", Value: 24 * time.Hour, Usage: "spans that ended this recently"}

// featureFlag picks a feature explicitly; otherwise it's inferred from the cwd.
var featureFlag = &cli.StringFlag{Name: "feature", Aliases: []string{"f"}, Usage: "feature (default: from cwd)"}

func main() {
	tracing.Init()
	d, err := newDeps()
	if err != nil {
		fail(err)
	}
	app := newApp(d)
	traceActions(app)
	if err := app.Run(context.Background(), os.Args); err != nil {
		fail(err)
	}
	tracing.Shutdown()
}

// newApp is f's command tree: what runs, and the source of the command list
// in `f -h` and AGENTS.md (commandDocs).
func newApp(d deps) *cli.Command {
	app := &cli.Command{
		Name:                  "f",
		HideHelpCommand:       true,
		EnableShellCompletion: true,
		Flags: []cli.Flag{
			&cli.StringSliceFlag{Name: "repo", Aliases: []string{"r"}, Usage: "repo (skips fzf)", Local: true},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			if c.NArg() > 1 {
				return fmt.Errorf("one feature name at a time")
			}
			return start(ctx, d, c.Args().First(), c.StringSlice("repo"))
		},
		ShellComplete: func(ctx context.Context, c *cli.Command) { printLines(feature.List(d.layout)) },
		Commands: []*cli.Command{
			{
				Name:   "plan",
				Usage:  "the feature's beads plan",
				Hidden: true,
				Commands: []*cli.Command{
					{
						Name:   "sync",
						Usage:  "refresh state.json's plan cache from beads (the f mod, after each turn)",
						Action: func(ctx context.Context, c *cli.Command) error { return planSync(ctx, d) },
					},
					{
						Name:   "show",
						Usage:  "print the plan: steps grouped by in progress, ready, blocked, done",
						Flags:  []cli.Flag{&cli.BoolFlag{Name: "tree", Usage: "what's left, as a dependency tree (/fplan)"}},
						Action: func(ctx context.Context, c *cli.Command) error { return planShow(ctx, d, c.Bool("tree")) },
					},
				},
			},
			{
				Name:   "creds",
				Usage:  "write the guard's filtered AWS and kube credentials; print their env as JSON (the f mod, at start)",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error { return creds(ctx) },
			},
			{
				Name:   "guard",
				Usage:  "the agent's command guard",
				Hidden: true,
				Commands: []*cli.Command{{
					Name:      "check",
					Usage:     "block or allow a bash command (the f mod, before each one)",
					ArgsUsage: "<command>",
					Action: func(ctx context.Context, c *cli.Command) error {
						return guardCheck(strings.Join(c.Args().Slice(), " "))
					},
				}},
			},
			{
				Name:   "checkpoint",
				Usage:  "snapshots of each repo around the agent's turns (the f mod)",
				Hidden: true,
				Commands: []*cli.Command{
					{Name: "begin", Usage: "snapshot each repo before a turn", Action: func(ctx context.Context, c *cli.Command) error {
						name, err := resolve(d, "")
						if err != nil {
							return err
						}
						unlock, err := feature.LockWork(d.layout, name, true)
						if err != nil {
							return err
						}
						defer unlock()
						return feature.CheckpointBegin(ctx, d.run, d.layout, name)
					}},
					{Name: "end", Usage: "record the turn (TurnsRef)", Flags: []cli.Flag{&cli.StringFlag{Name: "prompt", Usage: "the run's prompt: names its turn"}},
						Action: func(ctx context.Context, c *cli.Command) error {
							name, err := resolve(d, "")
							if err != nil {
								return err
							}
							unlock, err := feature.LockWork(d.layout, name, true)
							if err != nil {
								return err
							}
							defer unlock()
							_, err = feature.CheckpointEnd(ctx, d.run, d.layout, name, c.String("prompt"))
							return err
						}},
				},
			},
			{
				Name:   "resume",
				Usage:  "after a Herdr restart: restart the agent, nvim, review, prs in every feature workspace",
				Action: func(ctx context.Context, c *cli.Command) error { return resume(ctx, d) },
			},
			{
				Name:      "add",
				Usage:     "add repos to this feature",
				ArgsUsage: "[repo...]",
				Flags:     []cli.Flag{featureFlag},
				Action: func(ctx context.Context, c *cli.Command) error {
					return add(ctx, d, c.String("feature"), c.Args().Slice())
				},
				ShellComplete: func(ctx context.Context, c *cli.Command) {
					all, _ := feature.BaseRepos(d.layout)
					printLines(all)
				},
			},
			{
				Name:   "comment",
				Hidden: true,
				Usage:  "review comments for the agent (nvim: <leader>pc / <leader>ps; send also takes tuicr's)",
				Flags:  []cli.Flag{featureFlag},
				Commands: []*cli.Command{
					{Name: "add", Usage: "add a comment (JSON on stdin)", Flags: []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error {
							return commentAdd(d, c.String("feature"), os.Stdin)
						}},
					{Name: "list", Usage: "pending comments", Flags: []cli.Flag{featureFlag, &cli.BoolFlag{Name: "json"}},
						Action: func(ctx context.Context, c *cli.Command) error {
							return commentList(d, c.String("feature"), c.Bool("json"))
						}},
					{Name: "send", Usage: "send them (and tuicr's) to the agent and clear", Flags: []cli.Flag{featureFlag,
						&cli.BoolFlag{Name: "print", Usage: "print the prompt instead of sending it (the mod's /fsr)"}},
						Action: func(ctx context.Context, c *cli.Command) error {
							return commentSend(ctx, d, c.String("feature"), c.Bool("print"))
						}},
					{Name: "delete", Usage: "discard some (nvim: <leader>pp)", ArgsUsage: "<id>...", Flags: []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error {
							return commentDelete(d, c.String("feature"), c.Args().Slice())
						}},
					{Name: "clear", Usage: "discard them", Flags: []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error {
							return commentClear(d, c.String("feature"))
						}},
				},
			},
			{
				Name:      "goal",
				Hidden:    true,
				Usage:     "show or set this feature's goal",
				ArgsUsage: "[text]",
				Flags:     []cli.Flag{featureFlag},
				Action: func(ctx context.Context, c *cli.Command) error {
					return goal(ctx, d, c.String("feature"), strings.Join(c.Args().Slice(), " "))
				},
			},
			{
				Usage:  "delete removed features older than 14 days, branches included (f sync --all runs it too)",
				Name:   "empty-trash",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error {
					return feature.EmptyTrash(ctx, d.run, d.layout, feature.TrashRetention)
				},
			},
			{
				Name:  "trace",
				Usage: "where f spends time: open its traces in Jaeger (Docker)",
				Flags: []cli.Flag{sinceFlag},
				Action: func(ctx context.Context, c *cli.Command) error {
					return traceOpen(ctx, d, c.Duration("since"))
				},
				Commands: []*cli.Command{
					{
						Name:   "stop",
						Usage:  "stop the Jaeger container",
						Action: func(ctx context.Context, c *cli.Command) error { return traceStop(ctx, d) },
					},
					{
						Name:   "stats",
						Usage:  "per span: count, p50, p95, max; then the slowest runs (no Docker)",
						Flags:  []cli.Flag{sinceFlag},
						Action: func(ctx context.Context, c *cli.Command) error { return traceStats(c.Duration("since")) },
					},
				},
			},
			{
				Name:      "restore",
				Usage:     "bring back a removed feature (kept for 14 days); no name lists the trash",
				ArgsUsage: "[feature]",
				Action: func(ctx context.Context, c *cli.Command) error {
					return restore(ctx, d, c.Args().First())
				},
				ShellComplete: func(ctx context.Context, c *cli.Command) {
					var names []string
					for _, t := range feature.Trash(d.layout) {
						names = append(names, t.Name)
					}
					printLines(names)
				},
			},
			{
				Usage:     "fetch and add worktrees, then the beads issue, while the workspace is open (f <new>, f add)",
				Name:      "setup",
				Hidden:    true,
				ArgsUsage: "repo...",
				Flags:     []cli.Flag{featureFlag},
				Action: func(ctx context.Context, c *cli.Command) error {
					return setup(ctx, d, c.String("feature"), c.Args().Slice())
				},
			},
			{
				Usage:  "list the repos f offers, from its config",
				Name:   "repos",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error {
					repos, err := feature.BaseRepos(d.layout)
					printLines(repos)
					return err
				},
			},
			{
				Name:   "features",
				Usage:  "list the features",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error { printLines(feature.List(d.layout)); return nil },
			},
			{
				Usage:  "wait until f setup has added every repo (the f mod, before a turn)",
				Name:   "setup-wait",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error { return setupWait(ctx, d) },
			},
			{
				Usage:  "re-link a removed feature's worktrees in the trash and close its beads issue (the picker, detached)",
				Name:   "finish-remove",
				Hidden: true,
				Flags: []cli.Flag{
					&cli.StringFlag{Name: "dir"}, &cli.StringFlag{Name: "name"},
					&cli.StringFlag{Name: "issue"}, &cli.StringFlag{Name: "reason"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					return finishRemove(ctx, d, c.String("dir"), c.String("name"), c.String("issue"), c.String("reason"))
				},
			},
			{
				Usage:  "close removed features' Herdr workspaces (the picker, as it exits)",
				Name:   "close-workspaces",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error {
					for _, name := range c.Args().Slice() {
						_ = herdr.CloseWorkspace(ctx, d.run, name)
					}
					return nil
				},
			},
			{
				Usage:  "open the picker popup (the Herdr plugin's ctrl+space)",
				Name:   "open-picker",
				Hidden: true,
				Action: func(ctx context.Context, c *cli.Command) error { return herdr.OpenPicker(ctx, d.run, d.socket) },
			},
			{
				Name:  "sync",
				Usage: "after a PR merges: reset its repo to main (or rebase newer commits onto it)",
				Flags: []cli.Flag{
					featureFlag,
					&cli.BoolFlag{Name: "background", Hidden: true},
					&cli.BoolFlag{Name: "all", Usage: "every feature (launchd, every 30 min): refreshes all; resets wait for the one you're in and busy agents; never pushes"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Bool("all") {
						return syncAll(ctx, d)
					}
					return syncFeature(ctx, d, c.String("feature"), c.Bool("background"))
				},
				Commands: []*cli.Command{{
					Usage:  "print and clear the agent's sync notes (the f mod, before each prompt)",
					Name:   "notes",
					Hidden: true,
					// --take: what mods in sessions started before it went pass; it always took.
					Flags:  []cli.Flag{featureFlag, &cli.BoolFlag{Name: "take", Hidden: true}},
					Action: func(ctx context.Context, c *cli.Command) error { return takeSyncNotes(d, c.String("feature")) },
				}},
			},
			{
				Usage:     "focus one of the feature's tabs (cmd+ctrl+<key> in WezTerm)",
				Name:      "tab",
				Hidden:    true,
				ArgsUsage: "<key> (c chat · v nvim · a s e r g repos · p prs · x runner · t shell)",
				Action: func(ctx context.Context, c *cli.Command) error {
					return herdr.FocusTab(ctx, d.run, c.Args().First())
				},
			},
			{
				Name:  "runner",
				Usage: "the runner tab: the commands the agent queued, sent to the shell below a key each; results reach it with your next prompt",
				Flags: []cli.Flag{featureFlag},
				Action: func(ctx context.Context, c *cli.Command) error {
					name, err := resolve(d, c.String("feature"))
					if err != nil {
						return err
					}
					return runRunnerTab(ctx, d, name)
				},
				Commands: []*cli.Command{
					{
						Name:      "add",
						Usage:     "queue a command for you to run in the runner tab (the agent)",
						ArgsUsage: "'<command>'",
						Flags: []cli.Flag{
							featureFlag,
							&cli.StringFlag{Name: "why", Aliases: []string{"m"}, Usage: "one line: what it's for"},
						},
						Action: func(ctx context.Context, c *cli.Command) error {
							return runnerAdd(d, c.String("feature"), c.String("why"), c.Args().Slice())
						},
					},
					{
						Name:   "list",
						Usage:  "the steps and how they went",
						Flags:  []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error { return runnerList(d, c.String("feature")) },
					},
					{
						Name:   "clear",
						Usage:  "drop every step and its output",
						Flags:  []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error { return runnerClear(d, c.String("feature")) },
					},
					{
						Name:   "shell",
						Usage:  "the runner tab's shell: your zsh, recorded, marking where each command's output ends (f runner starts it)",
						Hidden: true,
						Flags:  []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error {
							name, err := resolve(d, c.String("feature"))
							if err != nil {
								return err
							}
							tracing.Finish(ctx) // Exec replaces this process: write the spans first
							return runnerShell(d, name)
						},
					},
				},
			},
			{
				Name:  "ci",
				Usage: "CI on this feature's PRs",
				Commands: []*cli.Command{{
					Name:  "fix",
					Usage: "send merge conflicts and failing checks (with failed job logs) to the agent: fix and push",
					Flags: []cli.Flag{featureFlag, &cli.BoolFlag{Name: "print", Usage: "print the prompt instead (for /fci)"}},
					Action: func(ctx context.Context, c *cli.Command) error {
						return ciFix(ctx, d, c.String("feature"), c.Bool("print"))
					},
				}},
			},
			{
				Name:      "review",
				Usage:     "review a repo in tuicr: the whole feature, committed and not (each repo tab runs it)",
				ArgsUsage: "<repo>",
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Args().Len() != 1 {
						return fmt.Errorf("usage: f review <repo>")
					}
					return review(ctx, d, c.Args().First())
				},
			},
			{
				Name:  "prs",
				Usage: "PRs for this feature",
				Flags: []cli.Flag{
					featureFlag,
					&cli.BoolFlag{Name: "refresh", Aliases: []string{"r"}, Usage: "look up live"},
					&cli.BoolFlag{Name: "no-open", Aliases: []string{"n"}, Usage: "don't open in browser"},
					&cli.BoolFlag{Name: "json", Usage: "machine-readable output"},
					&cli.StringFlag{Name: "add", Usage: "record a PR URL"},
					&cli.BoolFlag{Name: "copy", Aliases: []string{"c"}, Usage: "copy url: title lines"},
					&cli.BoolFlag{Name: "watch", Aliases: []string{"w"}, Usage: "live view with checks (the prs tab)"},
				},
				Action: func(ctx context.Context, c *cli.Command) error {
					if c.Bool("watch") {
						name, err := resolve(d, c.String("feature"))
						if err != nil {
							return err
						}
						return watchPRs(ctx, d, name)
					}
					return prs(ctx, d, c.String("feature"), prsOptions{
						refresh: c.Bool("refresh"),
						noOpen:  c.Bool("no-open") || c.Bool("json"),
						asJSON:  c.Bool("json"),
						addURL:  c.String("add"),
						copy:    c.Bool("copy"),
					})
				},
				Commands: []*cli.Command{
					{Name: "review", Usage: "print the unresolved review threads on this feature's open PRs as a prompt (/fprr sends it)",
						Flags: []cli.Flag{featureFlag},
						Action: func(ctx context.Context, c *cli.Command) error {
							return prsReview(ctx, d, c.String("feature"))
						}},
				},
			},
		},
	}
	app.CustomRootCommandHelpTemplate = rootHelp(app)
	return app
}

// traceActions gives every command's run a root span named after it ("f sync",
// "f checkpoint begin"); f sync --all keeps its flag, a different job.
func traceActions(cmd *cli.Command) {
	if cmd.Name == "trace" {
		return // f trace itself would only add noise to what it shows
	}
	if action := cmd.Action; action != nil {
		cmd.Action = func(ctx context.Context, c *cli.Command) error {
			name := c.FullName()
			if c.Name == "sync" && c.Bool("all") {
				name += " --all"
			}
			ctx, span := tracing.Root(ctx, name)
			span.SetAttributes(attribute.StringSlice("f.flags", c.LocalFlagNames()))
			err := action(ctx, c)
			tracing.End(span, err)
			return err
		}
	}
	for _, sub := range cmd.Commands {
		traceActions(sub)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "%s %v\n", red("error:"), err)
	tracing.Shutdown()
	os.Exit(1)
}

func printLines(lines []string) {
	for _, l := range lines {
		fmt.Println(l)
	}
}
