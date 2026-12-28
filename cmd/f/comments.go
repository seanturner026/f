package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/seanturner026/f/internal/comments"
	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/model"
)

// commentPlace is where comments belong: feature explicit, or the cwd's place.
func commentPlace(d deps, explicit string) (comments.Place, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return comments.Place{}, err
	}
	return comments.Find(d.layout, d.run, explicit, cwd)
}

// commentAdd reads a comment as JSON on stdin (as nvim/f.lua sends it) and saves it.
func commentAdd(d deps, explicit string, in io.Reader) error {
	place, err := commentPlace(d, explicit)
	if err != nil {
		return err
	}
	var c model.Comment
	if err := json.NewDecoder(in).Decode(&c); err != nil {
		return fmt.Errorf("comment add: read JSON from stdin: %w", err)
	}
	saved, err := place.Add(c)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(saved)
}

// commentList prints pending comments (JSON for nvim, or readable).
func commentList(d deps, explicit string, asJSON bool) error {
	place, err := commentPlace(d, explicit)
	if err != nil {
		return err
	}
	cs, err := place.Load()
	if err != nil {
		return err
	}
	if asJSON {
		if cs == nil {
			cs = []model.Comment{}
		}
		return json.NewEncoder(os.Stdout).Encode(cs)
	}
	if len(cs) == 0 {
		info("no pending comments")
		return nil
	}
	fmt.Print(model.CommentsMessage(cs))
	return nil
}

// commentDelete removes the pending comments with the given IDs (nvim's picker).
func commentDelete(d deps, explicit string, args []string) error {
	place, err := commentPlace(d, explicit)
	if err != nil {
		return err
	}
	ids := make([]int, len(args))
	for i, a := range args {
		if ids[i], err = strconv.Atoi(a); err != nil {
			return fmt.Errorf("comment delete: %q isn't a comment ID", a)
		}
	}
	return place.Delete(ids...)
}

func commentClear(d deps, explicit string) error {
	place, err := commentPlace(d, explicit)
	if err != nil {
		return err
	}
	return place.Clear()
}

// commentSend sends the pending comments (nvim's and, in a feature, tuicr's) to
// the place's agent as one prompt and clears them; with print it writes the
// prompt to stdout instead (the mod's /fsr submits it). If sending fails,
// they're kept and the message is copied.
func commentSend(ctx context.Context, d deps, explicit string, print bool) error {
	place, err := commentPlace(d, explicit)
	if err != nil {
		return err
	}
	cs, err := place.Load()
	if err != nil {
		return err
	}
	sent := make([]int, len(cs)) // delete exactly these: comments added meanwhile stay
	for i, c := range cs {
		sent[i] = c.ID
	}
	var sessions []feature.ReviewSession
	if place.Feature != "" {
		var reviewed []model.Comment
		if reviewed, sessions, err = feature.TuicrComments(ctx, d.run, d.layout, place.Feature); err != nil {
			return err
		}
		cs = append(cs, reviewed...)
	}
	if len(cs) == 0 {
		if !print {
			info("no pending comments")
		}
		return nil
	}
	msg := model.CommentsMessage(cs)
	if print {
		fmt.Print(msg)
	} else if err := promptOrCopy(ctx, place.Agent, msg); err != nil {
		return fmt.Errorf("%w (comments kept; message copied to clipboard)", err)
	}
	if err := place.Delete(sent...); err != nil {
		return err
	}
	if err := feature.DeleteTuicrComments(ctx, d.run, sessions); err != nil {
		return err
	}
	if !print {
		ok("sent %d comment(s) to the agent", len(cs))
	}
	return nil
}

// promptOrCopy sends msg to the agent; if that fails, msg goes on the
// clipboard so it isn't lost.
func promptOrCopy(ctx context.Context, to comments.Agent, msg string) error {
	err := to.Prompt(ctx, msg)
	if err != nil {
		_ = copyToClipboard(msg)
	}
	return err
}
