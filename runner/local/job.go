package local

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/proc"
)

type job struct {
	releaseSlot                                    func()
	group                                          string
	service                                        bool
	track                                          *trackedAction
	checkpointFailed                               bool
	owner                                          executionOwner
	id, ref, scope                                 string
	tty, sandbox                                   bool
	mode                                           core.AccessMode
	retryHint                                      bool
	p                                              proc.Process
	log                                            output
	start                                          time.Time
	done                                           chan struct{}
	mu                                             sync.Mutex
	state                                          string
	background, timedOut, reaped, writing, retired bool
	code                                           int
	duration                                       time.Duration
	refs                                           []string
	publishError                                   string
}

func (j *job) stop(timeout bool) {
	j.mu.Lock()
	if j.reaped || j.state != "Running" {
		j.mu.Unlock()
		return
	}
	j.state = "StopRequested"
	j.timedOut = timeout
	j.mu.Unlock()
	// Only Wait establishes the terminal outcome.
	go j.p.Stop()
}

func (j *job) unknown() bool { j.mu.Lock(); defer j.mu.Unlock(); return j.state == "Unknown" }

func (j *job) reap(timer *time.Timer, cleanup func()) {
	code, err := j.p.Wait()
	timer.Stop()
	if j.releaseSlot != nil {
		j.releaseSlot()
	}
	j.mu.Lock()
	j.reaped = true
	j.duration = time.Since(j.start)
	j.mu.Unlock()
	var checkpointFailed bool
	if j.track != nil {
		cleanup()
		// An incomplete change record must not erase a confirmed exit or
		// cause the caller to repeat an already executed command.
		checkpointFailed = j.track.finish(nil) != nil
		cleanup = nil
	}
	var refs []string
	var msg string
	if err == nil {
		refs, msg = j.log.archive.finish()
	}
	if cleanup != nil {
		cleanup()
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.refs, j.publishError = refs, msg
	j.checkpointFailed = checkpointFailed
	j.code = code
	switch {
	case err != nil:
		j.state = "Unknown"
	case j.state == "StopRequested":
		j.state = "Stopped"
	default:
		j.state = "Exited"
	}
	close(j.done)
}

func (j *job) reply(preview bool, cursor int64) (json.RawMessage, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	elapsed := j.duration
	if !j.reaped {
		elapsed = time.Since(j.start)
	}
	out := map[string]any{"state": j.state, "duration_ms": elapsed.Milliseconds(), "timed_out": j.timedOut, "truncated": false}
	out["sandboxed"] = j.sandbox
	out["started_at"] = j.start.UTC()
	if j.reaped {
		out["finished_at"] = j.start.Add(j.duration).UTC()
	}
	if j.group != "" {
		out["parallel_group"] = j.group
	}
	if j.service {
		out["untracked_service"] = true
	}
	if j.track != nil {
		if j.track.disabled() {
			out["checkpoint_disabled"] = true
		}
		if n := j.track.skippedFiles(); n > 0 {
			out["checkpoint_skipped"] = n
		}
	}
	if j.checkpointFailed {
		out["checkpoint_error"] = "checkpoint_failed"
	}
	if j.retryHint && j.state == "Exited" && j.code != 0 {
		out["sandbox_hint"] = sandboxHint
	}
	if j.background {
		out["job_id"] = j.id
		out["process_ref"] = j.ref
	}
	if j.state == "Exited" || j.state == "Stopped" {
		out["exit_code"] = j.code
		if j.state == "Exited" && j.code != 0 {
			out["exit_reason"] = "non_zero_exit"
		}
	}
	if len(j.refs) > 0 && j.publishError == "" {
		out["output_ref"] = j.refs[0]
		if len(j.refs) > 1 {
			out["output_refs"] = j.refs
		}
	}
	if j.publishError != "" {
		out["output_error"] = j.publishError
		out["truncated"] = true
	}
	if preview || cursor >= 0 {
		j.log.read(out, cursor, preview, j.tty)
	}
	data, err := json.Marshal(out)
	if j.state == "Unknown" {
		return data, core.ErrOutcomeUnknown
	}
	return data, err
}

func (r *Runner) lookup(id, ref string) *job {
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j == nil || j.ref != ref {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.background {
		return nil
	}
	return j
}

// WaitJob observes an existing generation without taking ownership of Wait.
func (r *Runner) WaitJob(ctx context.Context, id, ref string) (json.RawMessage, error) {
	j := r.lookup(id, ref)
	if j == nil {
		return nil, core.ErrOutcomeUnknown
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-j.done:
		return j.reply(true, 0)
	}
}

type request struct {
	ID     string `json:"job_id"`
	Ref    string `json:"process_ref"`
	Cursor int64  `json:"cursor"`
	Wait   int    `json:"wait_ms"`
	Chars  string `json:"chars"`
	Reason string `json:"reason"`
}

func (r *Runner) control(ctx context.Context, tc core.ToolContext) (json.RawMessage, error) {
	var in request
	d := json.NewDecoder(bytes.NewReader(tc.Call.Args))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, core.ErrInvalid
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil, core.ErrInvalid
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, core.ErrInvalid
		}
		fields[name] = value
	}
	if json.Unmarshal(tc.Call.Args, &in) != nil || in.Wait > 300000 {
		return nil, core.ErrInvalid
	}
	if in.Ref == "" {
		return nil, core.ErrDenied
	}
	delete(fields, "process_ref")
	args, _ := json.Marshal(fields)
	def, _ := core.BuiltinTool(tc.Call.Tool.Name)
	if err := core.ValidateToolArgs(def, args); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	j := r.lookup(in.ID, in.Ref)
	if j == nil || j.scope != tc.Scope || j.owner != r.owner(tc) {
		return nil, core.ErrDenied
	}
	switch tc.Call.Tool.Name {
	case "job_input":
		if !j.canInput(tc.Mode) {
			return nil, core.ErrDenied
		}
		if in.Chars == "" {
			return nil, core.ErrInvalid
		}
		j.mu.Lock()
		if j.writing || j.reaped || j.state != "Running" {
			j.mu.Unlock()
			return nil, core.ErrConflict
		}
		j.writing = true
		j.mu.Unlock()
		written := make(chan error, 1)
		go func() {
			n, err := j.p.Write([]byte(in.Chars))
			if n != len(in.Chars) || err != nil {
				err = core.ErrOutcomeUnknown
			}
			j.mu.Lock()
			j.writing = false
			j.mu.Unlock()
			written <- err
		}()
		select {
		case <-ctx.Done():
			return nil, core.ErrOutcomeUnknown
		case <-time.After(2 * time.Second):
			return nil, core.ErrOutcomeUnknown
		case err := <-written:
			if err != nil {
				return nil, err
			}
		}
		return j.reply(false, -1)
	case "job_stop":
		if strings.TrimSpace(in.Reason) == "" {
			return nil, core.ErrInvalid
		}
		j.stop(false)
		return j.reply(false, -1)
	default:
		change, err := j.log.watch(in.Cursor)
		if err != nil {
			return nil, err
		}
		if change != nil && in.Wait > 0 {
			t := time.NewTimer(time.Duration(in.Wait) * time.Millisecond)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-change:
			case <-j.done:
			case <-t.C:
			}
		}
		return j.reply(false, in.Cursor)
	}
}
