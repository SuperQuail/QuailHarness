package app

import (
	"context"
	"math"
	"time"
)

// Absolute admission times survive process restarts. Ignore
// durations beyond time.Duration's range rather than wrapping into the past.
func taskDeadline(r runRow, t taskRow) time.Time {
	earliest := t.Allocation.InheritedDeadline
	apply := func(base time.Time, seconds int64) {
		if base.IsZero() || seconds <= 0 || seconds > math.MaxInt64/int64(time.Second) {
			return
		}
		candidate := base.Add(time.Duration(seconds) * time.Second)
		if earliest.IsZero() || candidate.Before(earliest) {
			earliest = candidate
		}
	}
	apply(r.Started, r.Limits.Seconds)
	start := t.Started
	if start.IsZero() {
		start = r.Started
	}
	apply(start, t.Budget.Seconds)
	return earliest
}

// A new budget can tighten or extend an already running dispatch. A tool
// dispatched by a human approval runs outside the worker's context.
func (e *Engine) watchBudget(parent context.Context, t taskRow, approved bool) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(time.Hour)
		defer timer.Stop()
		for {
			change := e.watch()
			var latest runRow
			err := e.store.View(ctx, func(r Reader) error {
				var err error
				latest, err = get[runRow](r, "runs", t.RunID)
				if err == nil && approved {
					task, err := get[struct{ State, WaitReason string }](r, "tasks", t.ID)
					if err != nil {
						return err
					}
					if terminal(latest.State) || terminal(task.State) || task.WaitReason == "failed_attempt" {
						return context.Canceled
					}
				}
				if err != nil || t.InstanceID == "" || e.owner == nil && !approved {
					return err
				}
				// Another process can stop a branch without changing the run
				// state. Cancel even an executing tool in that branch.
				child, err := get[struct{ CancelOrigin string }](r, "instances", t.InstanceID)
				if err == nil && child.CancelOrigin != "" {
					return context.Canceled
				}
				return err
			})
			if err != nil {
				cancel(err)
				return
			}
			if latest.State == "CancelRequested" {
				cancel(context.Canceled)
				return
			}
			var timeout <-chan time.Time
			if until := taskDeadline(latest, t); !until.IsZero() {
				remaining := time.Until(until)
				if remaining <= 0 {
					cancel(context.DeadlineExceeded)
					return
				}
				timer.Reset(remaining)
				timeout = timer.C
			} else {
				timer.Stop()
			}
			select {
			case <-ctx.Done():
				return
			case <-e.ctx.Done():
				cancel(context.Cause(e.ctx))
				return
			case <-change:
			case <-e.poll():
			case <-timeout: // Re-read before cancelling to honor a racing extension.
			}
		}
	}()
	return ctx, func() { cancel(context.Canceled); <-done }
}
