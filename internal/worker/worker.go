// Package worker runs independent source pages against the persistent queue.
package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/teamsillybees/glean/internal/collect"
	"github.com/teamsillybees/glean/internal/store"
)

type Worker struct {
	Store   *store.Store
	Sources map[string]collect.Source
}

// Step processes at most one due page. An upstream failure belongs to its job.
func (w Worker) Step(ctx context.Context, mode string) (bool, error) {
	j, err := w.Store.Claim(ctx, mode)
	if err != nil || j == nil {
		return false, err
	}
	var page collect.Page
	var fetchErr error
	reused, err := w.Store.ReusePage(ctx, j)
	if reused && err == nil {
		return true, nil
	}
	if err == nil && j.Scope.Source == "history" {
		page, fetchErr = w.Store.HistoryPage(ctx, j)
	} else if err == nil {
		source := w.Sources[j.Scope.Source]
		if source == nil {
			return true, w.Store.Fail(ctx, j, collect.SourceError{Message: "来源未注册"}, 0)
		}
		page, fetchErr = source.Fetch(ctx, j.Scope, j.Cursor)
	}
	if err == nil && fetchErr == nil && ctx.Err() == nil {
		if j.Scope.Kind == "oai" {
			page, err = w.Store.TrackedPreprints(ctx, j.TopicID, page)
		}
		if err == nil {
			err = w.Store.Complete(ctx, j, page)
		}
		if err == nil {
			return true, nil
		}
	}
	// A stopping process has a short independent budget to release its lease.
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if ctx.Err() != nil || errors.Is(err, store.ErrLostClaim) {
		return true, w.Store.Fail(finish, j, collect.SourceError{Retry: true}, 0)
	}
	if fetchErr == nil {
		if store.Transient(err) {
			return true, w.Store.Fail(finish, j, collect.SourceError{Message: "数据库暂时不可用，将重读本页", Retry: true, After: 2 * time.Second}, 0)
		}
		reason := store.DBError(err)
		if errors.Is(err, store.ErrPagination) {
			reason = store.ErrPagination.Error()
		}
		return true, w.Store.Fail(finish, j, collect.SourceError{Message: reason}, 0)
	}
	var failure *collect.SourceError
	if !errors.As(fetchErr, &failure) {
		return true, w.Store.Fail(finish, j, collect.SourceError{Message: "读取来源失败"}, 0)
	}
	result := *failure
	if result.Retry {
		result.After = max(time.Second<<min(j.Attempts, 8), result.After)
		result.Retry = j.Attempts < 6
	}
	sourceDelay := result.After
	if result.Pending {
		sourceDelay = 0
	}
	return true, w.Store.Fail(finish, j, result, sourceDelay)
}

func (w Worker) Run(ctx context.Context, mode string, count int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var group sync.WaitGroup
	var once sync.Once
	var firstErr error
	for range count {
		group.Go(func() {
			backoff := time.Second
			for ctx.Err() == nil {
				work, err := w.Step(ctx, mode)
				if err != nil {
					if store.Transient(err) {
						select {
						case <-ctx.Done():
							return
						case <-time.After(backoff):
						}
						backoff = min(time.Minute, backoff*2)
						continue
					}
					if ctx.Err() == nil {
						once.Do(func() { firstErr = err; cancel() })
					}
					return
				}
				backoff = time.Second
				if !work {
					select {
					case <-ctx.Done():
						return
					case <-time.After(time.Second):
					}
				}
			}
		})
	}
	group.Wait()
	return firstErr
}
