package comments_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/seanturner026/f/internal/comments"
	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/model"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	l := feature.NewLayout(filepath.Join(base, "home"))
	feat := feature.Dir(l, "feat")
	write(t, filepath.Join(feat, "app", ".git"), "gitdir: x")
	write(t, filepath.Join(feat, ".context", "feature.json"), "{}")
	write(t, filepath.Join(feat, "app", ".context", "agent.json"), `{"hc":"other"}`)
	study := filepath.Join(base, "study")
	write(t, filepath.Join(study, ".context", "agent.json"), `{"hc":"tutor"}`)
	write(t, filepath.Join(study, "a", "b", "x.typ"), "")
	write(t, filepath.Join(base, "empty", ".context", "agent.json"), `{}`)
	write(t, filepath.Join(base, "broken", ".context", "agent.json"), `{`)
	write(t, filepath.Join(base, "none", ".context", "note.json"), `{}`)

	inFeature := comments.Place{Root: feat, Feature: "feat", Agent: comments.HerdrTUI{Dir: feat}}
	optedIn := comments.Place{Root: study, Agent: comments.HerdrApp{Terminal: "tutor"}}
	tests := []struct {
		name, explicit, cwd string
		want                comments.Place
		wantErr             string
	}{
		{name: "feature root", cwd: feat, want: inFeature},
		{name: "a feature's repo, even one that opted in", cwd: filepath.Join(feat, "app"), want: inFeature},
		{name: "named feature from elsewhere", explicit: "feat", cwd: study, want: inFeature},
		{name: "opted-in folder", cwd: study, want: optedIn},
		{name: "below it", cwd: filepath.Join(study, "a", "b"), want: optedIn},
		{name: "unknown feature", explicit: "nope", cwd: study, wantErr: feature.ErrNotFound.Error()},
		{name: "not opted in", cwd: filepath.Join(base, "none"), wantErr: comments.ErrNoPlace.Error()},
		{name: "names no terminal", cwd: filepath.Join(base, "empty"), wantErr: "want {"},
		{name: "broken file", cwd: filepath.Join(base, "broken"), wantErr: "agent.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := comments.Find(l, nil, tt.explicit, tt.cwd)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestPlaceKeepsComments(t *testing.T) {
	t.Parallel()
	p := comments.Place{Root: t.TempDir()}
	tests := []struct {
		name    string
		add     model.Comment
		wantID  int
		wantErr bool
	}{
		{name: "first gets id 1", add: model.Comment{File: "argocd/a.yaml", Line1: 3, Note: "n"}, wantID: 1},
		{name: "second gets id 2", add: model.Comment{File: "argocd/b.yaml", Line1: 1, Line2: 4, Note: "n"}, wantID: 2},
		{name: "missing note", add: model.Comment{File: "argocd/a.yaml", Line1: 1}, wantErr: true},
		{name: "missing file", add: model.Comment{Line1: 1, Note: "n"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := p.Add(tt.add)
			if tt.wantErr {
				if !errors.Is(err, comments.ErrBadComment) {
					t.Fatalf("err = %v, want ErrBadComment", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.ID != tt.wantID || got.Line2 < got.Line1 {
				t.Errorf("got %+v", got)
			}
		})
	}
	cs, _ := p.Load()
	if len(cs) != 2 {
		t.Fatalf("want 2 saved, got %d", len(cs))
	}
	if err := p.Delete(cs[0].ID, 99); err != nil {
		t.Fatal(err)
	}
	if left, _ := p.Load(); len(left) != 1 || left[0].ID != cs[1].ID {
		t.Errorf("after deleting #%d: %+v, want only #%d", cs[0].ID, left, cs[1].ID)
	}
	if err := p.Clear(); err != nil {
		t.Fatal(err)
	}
	if cs, _ := p.Load(); len(cs) != 0 {
		t.Errorf("after clear: %v", cs)
	}
}

type fakeRunner struct {
	got []string
	err error
}

func (r *fakeRunner) Run(_ context.Context, _, name string, args ...string) (string, error) {
	r.got = append([]string{name}, args...)
	return "", r.err
}

func TestHerdrAppPrompt(t *testing.T) {
	t.Parallel()
	r := &fakeRunner{}
	a := comments.HerdrApp{Run: r, Terminal: "tutor"}
	if err := a.Prompt(context.Background(), "- why?"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"hc", "send", "--", "tutor", "- why?"}; !slices.Equal(r.got, want) {
		t.Errorf("ran %q, want %q", r.got, want)
	}
	r.err = errors.New("hc send -- tutor - why?: no terminal named tutor")
	err := a.Prompt(context.Background(), "- why?")
	if err == nil || strings.Contains(err.Error(), "- why?") || !strings.Contains(err.Error(), "no terminal") {
		t.Errorf("err = %v, want hc's reason without the message", err)
	}
}
