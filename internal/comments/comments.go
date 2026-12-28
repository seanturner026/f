// Package comments keeps the comments nvim leaves for an agent, and knows where
// they belong: an f feature, or any folder that opts in.
package comments

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/model"
)

// ErrBadComment means a comment is missing its file, lines, or note.
var ErrBadComment = errors.New("comment needs file, line1, and note")

// ErrNoPlace means a folder is neither in a feature nor opted in.
var ErrNoPlace = errors.New("comments aren't set up here: no f feature, and no .context/agent.json")

// optIn is .context/agent.json. It names a terminal, never a command: a cloned
// repo could bring its own file.
type optIn struct {
	HC string `json:"hc"`
}

// Place is where comments belong. nvim/f.lua finds the same places.
type Place struct {
	Root    string // holds .context/comments.json; files are relative to it
	Feature string // "" for a folder that opted in
	Agent   Agent
}

// Find returns the place of feature explicit, or else of cwd: the feature it's
// in, or the nearest folder above with .context/agent.json.
func Find(l feature.Layout, r Runner, explicit, cwd string) (Place, error) {
	name, err := feature.Resolve(l, explicit, cwd)
	if err == nil {
		dir := feature.Dir(l, name)
		return Place{Root: dir, Feature: name, Agent: HerdrTUI{Run: r, Dir: dir}}, nil
	}
	if !errors.Is(err, feature.ErrNotInFeature) {
		return Place{}, err
	}
	for dir := cwd; ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, feature.ContextDir, "agent.json")
		raw, err := os.ReadFile(path)
		if err == nil {
			var to optIn
			if err := json.Unmarshal(raw, &to); err != nil {
				return Place{}, fmt.Errorf("%s: %w", path, err)
			}
			if to.HC == "" {
				return Place{}, fmt.Errorf(`%s: want {"hc": "<terminal name>"}`, path)
			}
			return Place{Root: dir, Agent: HerdrApp{Run: r, Terminal: to.HC}}, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Place{}, fmt.Errorf("find comments: %w", err)
		}
		if dir == filepath.Dir(dir) {
			return Place{}, ErrNoPlace
		}
	}
}

func (p Place) path() string {
	return filepath.Join(p.Root, feature.ContextDir, "comments.json")
}

// Load reads the pending comments; a missing file is none.
func (p Place) Load() ([]model.Comment, error) {
	raw, err := os.ReadFile(p.path())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load comments: %w", err)
	}
	var cs []model.Comment
	if err := json.Unmarshal(raw, &cs); err != nil {
		return nil, fmt.Errorf("load comments: %w", err)
	}
	return cs, nil
}

// update changes the pending comments under a lock (nvim adds while
// f comment send deletes).
func (p Place) update(fn func([]model.Comment) []model.Comment) error {
	unlock, err := feature.LockFile(p.path()+".lock", true)
	if err != nil {
		return err
	}
	defer unlock()
	cs, err := p.Load()
	if err != nil {
		return err
	}
	if cs = fn(cs); cs == nil {
		cs = []model.Comment{}
	}
	if err := feature.WriteJSON(p.path(), cs); err != nil {
		return fmt.Errorf("save comments: %w", err)
	}
	return nil
}

// Add appends a comment, assigning the next ID.
func (p Place) Add(c model.Comment) (model.Comment, error) {
	if c.File == "" || c.Line1 < 1 || c.Note == "" {
		return model.Comment{}, ErrBadComment
	}
	if c.Line2 < c.Line1 {
		c.Line2 = c.Line1
	}
	err := p.update(func(cs []model.Comment) []model.Comment {
		for _, x := range cs {
			c.ID = max(c.ID, x.ID)
		}
		c.ID++
		return append(cs, c)
	})
	return c, err
}

// Delete removes the pending comments with the given IDs.
func (p Place) Delete(ids ...int) error {
	return p.update(func(cs []model.Comment) []model.Comment {
		return slices.DeleteFunc(cs, func(c model.Comment) bool { return slices.Contains(ids, c.ID) })
	})
}

// Clear removes all pending comments.
func (p Place) Clear() error {
	return p.update(func([]model.Comment) []model.Comment { return nil })
}
