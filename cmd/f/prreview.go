package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/seanturner026/f/internal/feature"
	"github.com/seanturner026/f/internal/github"
	"github.com/seanturner026/f/internal/model"
)

// prsReview prints the unresolved review threads on the feature's open PRs
// as one prompt (nothing if there are none); the mod's /fprr sends it.
func prsReview(ctx context.Context, d deps, explicit string) error {
	name, err := resolve(d, explicit)
	if err != nil {
		return err
	}
	state, err := feature.LoadState(d.layout, name)
	if err != nil {
		return err
	}
	// One GitHub query per PR: all at once.
	active := model.Active(state.PRs)
	threads := make([][]model.ReviewThread, len(active))
	errs := make([]error, len(active))
	var wg sync.WaitGroup
	for i, p := range active {
		wg.Go(func() {
			threads[i], errs[i] = github.ReviewThreads(ctx, d.run, feature.RepoDir(d.layout, name, p.Repo), p)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	var reviews []model.PRReview
	for i, p := range active {
		if len(threads[i]) > 0 {
			reviews = append(reviews, model.PRReview{PR: p, Threads: threads[i]})
		}
	}
	if len(reviews) > 0 {
		fmt.Print(model.ReviewMessage(reviews))
	}
	return nil
}
