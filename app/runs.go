package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/superquail/quailharness/app/internal/approval"
	"github.com/superquail/quailharness/core"
)

type runRow struct {
	Run
	Transcript        []lineRef
	Input             core.Message
	UserTextBytes     *int `json:",omitempty"`
	Timeline          []timelineAppend
	UserStopped       bool               // A user stop, distinct from deletion and worker loss.
	ApprovalProgress  *approval.Progress `json:",omitempty"`
	FailedInputs      []string           // accepted user corrections retained when a run fails
	Key, ModelID      string
	Started           time.Time
	Limits            Budget
	Reserved          usageHold
	Plans             []plan
	Rejected          []string
	RejectedPlans     map[int]string
	QuestionID        string
	ModelSwitchReason string
	ModelResponded    bool // A live main-task request succeeded, even if later work fails.
	Result            RunResult
}

type taskRow struct {
	// Only a user correction advances this number. Job notifications, answers
	// to ask_user and ordinary task bookkeeping do not invalidate proposals.
	InstructionVersion int64
	// A human approval can dispatch on a different goroutine or engine.
	// Keep the call and its local process lease until the receipt commits.
	ApprovalExecutors  map[string]string `json:",omitempty"`
	ReasoningEffort    string            `json:"reasoningEffort,omitempty"`
	InheritedReview    bool              // A narrower delegate still needs its parent's per-call review.
	SummaryOnly        bool
	Allocation         allocation
	Workspace          core.WorkspaceRef
	WorkspacePath      string
	DelegationBase     string
	DelegationBaseline string
	InitialSnapshot    string
	Task
	Started                                             time.Time
	SessionID, Scope, InstanceID, Role, ModelID, Prompt string
	Template                                            TemplateRef
	Tools, Loaded                                       []core.ToolRef
	Mode                                                core.AccessMode
	Skills                                              []Skill
	Refs, Children                                      []string
	Inbox                                               []core.Message
	MaxSteps, Attempt, Depth                            int
	Cancel                                              bool
	Budget                                              Budget
	Consumed                                            core.Usage
	Reserved                                            usageHold
	CheckpointID                                        string
	Controller                                          string
}

// Byte-oriented stores have no session_id index. Admission is serialized
// by the session's Busy field, and only a new run can move this pointer.
const lastRunBucket = "session_last_run"

func emit(tx Transaction, r *runRow, event Event) error {
	if _, sql := tx.(sqlTx); !sql && event.Kind == "run.started" {
		if err := put(tx, lastRunBucket, r.SessionID, r.ID); err != nil {
			return err
		}
	}
	r.Cursor++
	event.Seq, event.Version = r.Cursor, r.Version
	event.RunID = r.ID
	event.Persistent = true
	event.ID = uid()
	outcome, decision, err := classifyEvent(tx, event)
	if err != nil {
		return err
	}
	rec := eventRecord{Event: event, AuditOutcome: outcome, DecisionReason: decision}
	if err := put(tx, "events:"+r.ID, fmt.Sprintf("%020d", event.Seq), rec); err != nil {
		return err
	}
	return put(tx, "runs", r.ID, r)
}

func (s runsService) Status(ctx context.Context, id string) (Run, error) {
	var run Run
	err := s.store.View(ctx, func(r Reader) error {
		var err error
		run, err = runHeader(r, id)
		return err
	})
	return run, err
}

func (s runsService) ByKey(ctx context.Context, key string) (Run, error) {
	op, err := read[operation](ctx, s.Engine, "requests", key)
	if err != nil {
		return Run{}, err
	}
	if op.Kind != "run.send" && op.Kind != "context.compact" {
		return Run{}, core.ErrConflict
	}
	var r Run
	if err := decode(op.Value, &r); err != nil {
		return Run{}, err
	}
	return s.Status(ctx, r.ID)
}

func (s runsService) Result(ctx context.Context, id string) (RunResult, error) {
	r, err := read[runRow](ctx, s.Engine, "runs", id)
	res := r.Result
	res.RunID = r.ID
	res.State = r.State
	res.WaitReason = r.WaitReason
	res.ApprovalID = r.ApprovalID
	return res, err
}

func (e *Engine) waitRun(ctx context.Context, id string, block bool) (RunResult, error) {
	return waitUntil(ctx, e, func() (RunResult, bool, error) {
		r, err := e.Runs().Result(ctx, id)
		if err != nil {
			return RunResult{RunID: id}, false, err
		}
		done := terminal(r.State) || block && (r.WaitReason == "approval" || r.WaitReason == "input")
		return r, done, nil
	})
}

func (s runsService) Wait(ctx context.Context, id string) (RunResult, error) {
	return s.waitRun(ctx, id, false)
}

// requestRunCancel records intent only. The worker observes the committed
// request and releases ownership in finishRoot, after joining its children.
func requestRunCancel(tx Transaction, r *runRow, reason string) error {
	r.State, r.WaitReason, r.Result.Reason = "CancelRequested", "", reason
	r.Version++
	return emit(tx, r, Event{TaskID: r.TaskID, Kind: "run.cancel"})
}

func (s runsService) control(ctx context.Context, id, action, value string, upload *appendUpload, opts []Option) (Receipt, error) {
	input := []any{id, value}
	if upload != nil {
		input = []any{id, upload.session.ID, upload.parts, upload.images, upload.userTextBytes}
	}
	rec, err := mutate(ctx, s.Engine, "run."+action, input, opts, func(tx Transaction, o Option) (Receipt, error) {
		r, err := get[runRow](tx, "runs", id)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, r.Version); err != nil {
			return Receipt{}, err
		}
		if r.State != "Running" {
			return Receipt{}, core.ErrConflict
		}
		if s.blockedSessions[r.SessionID] {
			return Receipt{}, ErrHistoryOnly
		}
		switch action {
		case "cancel":
			r.UserStopped = true
			err = requestRunCancel(tx, &r, value)
			return receipt(id, r.State, r.Version), err
		case "append":
			t, err := get[taskRow](tx, "tasks", r.TaskID)
			if err != nil {
				return Receipt{}, err
			}
			if t.SummaryOnly || t.State != "Running" || t.Cancel || r.ChildConversation && (r.WaitReason != "input" || upload != nil) {
				return Receipt{}, core.ErrConflict
			}
			if r.ChildConversation {
				if err := answerAgentQuestion(tx, &r, value); err != nil {
					return Receipt{}, err
				}
				break
			}
			msg := core.Message{Role: "user", Text: value}
			entry := timelineAppend{Text: value, RequestKey: workbenchKey(o.key)}
			if upload != nil {
				msg.Parts, err = upload.store(tx, r, t)
				if err != nil {
					return Receipt{}, err
				}
				entry.MessageID, entry.Parts, entry.UserTextBytes = uid(), msg.Parts, upload.userTextBytes
			}
			if strings.TrimSpace(value) == "" && !modelInputHasImage(msg) {
				return Receipt{}, core.ErrInvalid
			}
			if r.WaitReason == "input" {
				answer := value
				if upload != nil {
					// Tool results are text-only. Deliver the parts to the main
					// task without invalidating the pending question's receipt.
					answer = "The user supplied a separate message with attachments."
					t.Inbox = append(t.Inbox, msg)
					if err = put(tx, "tasks", t.ID, t); err != nil {
						return Receipt{}, err
					}
				}
				if err = resolveQuestion(tx, &r, "", answer); err != nil {
					return Receipt{}, err
				}
			} else if err = appendInstruction(tx, &r, &t, msg); err != nil {
				return Receipt{}, err
			}
			// Supersession and question resolution can emit events first.
			entry.Seq = r.Cursor + 1
			r.Timeline = append(r.Timeline, entry)
		default:
			return Receipt{}, core.ErrInvalid
		}
		r.Version++
		return receipt(id, r.State, r.Version), emit(tx, &r, Event{TaskID: r.TaskID, Kind: "run." + action})
	})
	if err == nil && action == "cancel" {
		s.stopRun(id)
	}
	return rec, err
}

func (s runsService) Append(ctx context.Context, id, text string, opts ...Option) (Receipt, error) {
	return s.control(ctx, id, "append", text, nil, opts)
}

func (s runsService) Cancel(ctx context.Context, id, reason string, opts ...Option) (Receipt, error) {
	return s.control(ctx, id, "cancel", reason, nil, opts)
}

type Subscription struct {
	e    *Engine
	id   string
	seq  int64
	mu   sync.Mutex
	done chan struct{}
	once sync.Once
}

func (s eventsService) Subscribe(ctx context.Context, id string, after int64) (*Subscription, error) {
	r, err := s.Runs().Status(ctx, id)
	if err != nil {
		return nil, err
	}
	if after < 0 || after > r.Cursor {
		return nil, core.ErrCursorExpired
	}
	return &Subscription{e: s.Engine, id: id, seq: after, done: make(chan struct{})}, nil
}

func (s *Subscription) Close() error { s.once.Do(func() { close(s.done) }); return nil }

func (s *Subscription) Next(ctx context.Context) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		select {
		case <-s.done:
			return Event{}, io.EOF
		default:
		}
		ch := s.e.watch()
		r, err := s.e.Runs().Status(ctx, s.id)
		if err != nil {
			return Event{}, err
		}
		if r.Cursor > s.seq {
			ev, err := read[Event](ctx, s.e, "events:"+s.id, fmt.Sprintf("%020d", s.seq+1))
			if err == nil {
				s.seq++
			}
			return ev, err
		}
		if terminal(r.State) {
			return Event{}, io.EOF
		}
		select {
		case <-s.done:
			return Event{}, io.EOF
		case <-ctx.Done():
			return Event{}, ctx.Err()
		case <-s.e.ctx.Done():
			return Event{}, context.Cause(s.e.ctx)
		case <-ch:
		case <-s.e.poll():
		}
	}
}

func (s eventsService) Ack(ctx context.Context, id string, seq int64) error {
	return s.update(ctx, func(tx Transaction) error {
		r, err := get[runRow](tx, "runs", id)
		if err != nil {
			return err
		}
		if seq < 0 || seq > r.Cursor {
			return core.ErrInvalid
		}
		n, err := get[int64](tx, "acks", id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return err
		}
		if seq <= n {
			return nil
		}
		return put(tx, "acks", id, seq)
	})
}

func (s eventsService) Trace(ctx context.Context, id string, p Page) (PageOf[Event], error) {
	if _, err := s.Runs().Status(ctx, id); err != nil {
		return PageOf[Event]{}, err
	}
	xs, err := list[Event](ctx, s.Engine, "events:"+id)
	if err != nil {
		return PageOf[Event]{}, err
	}
	sort.Slice(xs, func(i, j int) bool { return xs[i].Seq < xs[j].Seq })
	return pageOf(xs, p)
}

func badBudget(b Budget) bool { return b.Calls < 0 || b.Seconds < 0 || b.Tokens < 0 || b.MicroUSD < 0 }

func number(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}

func add(dst **int64, x *int64) {
	if x != nil {
		n := number(*dst) + *x
		*dst = &n
	}
}

func sumUsage(dst *core.Usage, u core.Usage) {
	add(&dst.CacheReadTokens, u.CacheReadTokens)
	add(&dst.CacheWriteTokens, u.CacheWriteTokens)
	add(&dst.InputTokens, u.InputTokens)
	add(&dst.OutputTokens, u.OutputTokens)
	add(&dst.CostMicroUSD, u.CostMicroUSD)
	dst.UnknownCount += u.UnknownCount
	if u.CostMicroUSD == nil && u.UnknownCount == 0 {
		dst.UnknownCount++
	}
	dst.ElapsedMillis += u.ElapsedMillis
}

func exceeds(u core.Usage, b Budget) bool {
	return b.Calls > 0 && u.Calls > b.Calls || b.Tokens > 0 && !fits(b.Tokens, number(u.InputTokens), number(u.OutputTokens), number(u.CacheReadTokens), number(u.CacheWriteTokens)) || b.MicroUSD > 0 && (u.UnknownCount > 0 || number(u.CostMicroUSD) > b.MicroUSD)
}

func (s usageService) SetBudget(ctx context.Context, id string, b Budget, opts ...Option) (Receipt, error) {
	return mutate(ctx, s.Engine, "usage.set", []any{id, b}, opts, func(tx Transaction, o Option) (Receipt, error) {
		r, err := get[runRow](tx, "runs", id)
		if err != nil {
			return Receipt{}, err
		}
		if err = requireVersion(o, r.Version); err != nil {
			return Receipt{}, err
		}
		if terminal(r.State) || badBudget(b) {
			return Receipt{}, core.ErrInvalid
		}
		if exceedsReserved(r.Result.Usage, r.Reserved, b) || (b.Seconds > 0 && int64(time.Since(r.Started)/time.Second) >= b.Seconds) {
			return Receipt{}, core.ErrBudgetExceeded
		}
		r.Limits = b
		if err = checkPools(tx, r, nil, false); err != nil {
			return Receipt{}, err
		}
		r.Version++
		return receipt(id, r.State, r.Version), emit(tx, &r, Event{Kind: "budget.changed", Data: raw(b)})
	})
}

func (s usageService) Summary(ctx context.Context, id string) (core.Usage, error) {
	r, err := s.Runs().Result(ctx, id)
	return r.Usage, err
}
