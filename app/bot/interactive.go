package bot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/superquail/quailharness/core"
)

// A pending turn is not a committed answer (or a pending dispatch). Keep
// request identity stable across edits, subscribers and process restarts.
type draftTurn struct {
	Request Request
	Owner   string
	Version int64
	Edits   map[string]Control
}

// A receipt identifies an edit without copying user text into the key log.
type turnReceipt struct {
	State   string
	Version int64
	Edits   map[string]string
}

func editDigest(in Control) string {
	b, _ := json.Marshal(in)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (h *thread) closeDraft(d *draftTurn, state string) {
	h.Active = nil
	if state == "Cancelled" {
		// Keep the original utterances for the next conversation. Discard
		// previews and proposed actions, and reserve even an unedited key.
		h.Turns = append(h.Turns, Turn{Request: d.Request, Stopped: true, SupplementBreaks: d.supplementBreaks()})
	} else if len(d.Edits) == 0 {
		return
	}
	rec := turnReceipt{State: state, Version: d.Version, Edits: make(map[string]string, len(d.Edits))}
	for key, edit := range d.Edits {
		rec.Edits[key] = editDigest(edit)
	}
	if h.Closed == nil {
		h.Closed = make(map[string]turnReceipt)
	}
	h.Closed[d.Request.Key] = rec
}

// The same operation key cannot be reused as a send, edit or project control.
func (h *thread) reservedKey(key string) error {
	switch h.Closed[key].State {
	case "Cancelled":
		return context.Canceled
	case "Failed":
		// Retrying the original prompt would discard its corrections.
		return core.ErrConflict
	}
	if h.Active != nil {
		if _, used := h.Active.Edits[key]; used {
			return core.ErrConflict
		}
	}
	for _, turn := range h.Closed {
		if _, used := turn.Edits[key]; used {
			return core.ErrConflict
		}
	}
	return nil
}

func (r Request) Input() string {
	if r.Supplement == "" {
		return r.Text
	}
	return r.Text + "\n" + r.Supplement
}

// Inputs splits only at validated append boundaries. A single append may
// itself contain newlines, so an invalid offset cannot be guessed from text.
func (t Turn) Inputs() []string {
	parts := []string{t.Request.Text}
	s := t.Request.Supplement
	if s == "" {
		return parts
	}
	start := 0
	for _, end := range t.SupplementBreaks {
		if end <= start || end >= len(s)-1 || s[end] != '\n' {
			return []string{t.Request.Text, s}
		}
		parts = append(parts, s[start:end])
		start = end + 1
	}
	return append(parts, s[start:])
}

func (d *draftTurn) supplementBreaks() []int {
	var edits []Control
	for _, e := range d.Edits {
		if e.Action == "append" {
			edits = append(edits, e)
		}
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].Version < edits[j].Version })
	var breaks []int
	s := d.Request.Supplement
	pos := 0
	for i, e := range edits {
		if i > 0 {
			if pos >= len(s) || s[pos] != '\n' || edits[i-1].Version == e.Version {
				return nil
			}
			breaks = append(breaks, pos)
			pos++
		}
		if !strings.HasPrefix(s[pos:], e.Text) {
			return nil
		}
		pos += len(e.Text)
	}
	if pos != len(s) {
		return nil
	}
	return breaks
}

func (r Request) matches(in Request) bool {
	r.Supplement = ""
	return r == in
}

// Preview is a replaceable snapshot. Its version advances on user actions,
// never on token arrival. A reader cannot mutate or cancel its producer.
type Preview struct {
	RunID            string   `json:"runID"`
	Version          int64    `json:"version"`
	State            string   `json:"state"`
	Input            string   `json:"input"`
	Inputs           []string `json:"inputs,omitempty"`
	Text             string   `json:"text,omitempty"`
	ReasoningSummary string   `json:"reasoningSummary,omitempty"`
	ReasoningKind    string   `json:"reasoningKind,omitempty"`
}

func (d *draftTurn) snapshot() Preview {
	p := Preview{RunID: d.Request.Key, Version: d.Version, Input: d.Request.Input(), State: "Running"}
	p.Inputs = Turn{Request: d.Request, SupplementBreaks: d.supplementBreaks()}.Inputs()
	return p
}

type interactiveTurn struct {
	mu      sync.Mutex
	changed chan struct{}
	preview Preview
	cancel  context.CancelFunc
	done    bool
	err     error
	reply   Reply
}

func (r *interactiveTurn) notify() {
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *interactiveTurn) watch(ctx context.Context, emit func(Preview) error) (Reply, error) {
	for {
		r.mu.Lock()
		p, ch, done, reply, err := r.preview, r.changed, r.done, r.reply, r.err
		r.mu.Unlock()
		if done {
			return reply, err
		}
		p.Inputs = slices.Clone(p.Inputs)
		if err := emit(p); err != nil {
			return Reply{}, err
		}
		select {
		case <-ctx.Done():
			return Reply{}, ctx.Err()
		case <-ch:
		}
	}
}

// Called with the writer held. Never automatically issue a billable model
// request when recovering a turn abandoned by a previous process.
func (s *Service) recoverTurn(ctx context.Context, h *thread) error {
	d := h.Active
	if d == nil {
		return nil
	}
	if d.Owner == s.owner.ID {
		if s.current != nil {
			return nil
		}
	} else {
		alive, err := s.owner.Alive(d.Owner)
		if err != nil || alive {
			return err
		}
	}
	d.Version++
	h.closeDraft(d, "Cancelled")
	return s.save(ctx, h)
}

func (s *Service) ActiveTurn(ctx context.Context) (*Preview, error) {
	h, err := s.load(ctx)
	if err != nil || h.Active == nil {
		return nil, err
	}
	p := h.Active.snapshot()
	return &p, nil
}

// Interact starts or rejoins one turn. An empty text only subscribes by key.
// Explicit commands use the existing serialized admission and replay path.
func (s *Service) Interact(ctx context.Context, in Request, emit func(Preview) error) (out Reply, err error) {
	if emit == nil || in.Supplement != "" || strings.TrimSpace(in.Key) == "" ||
		in.Mode != "" && in.Mode != core.ReadOnly && in.Mode != core.WorkspaceWrite {
		return out, core.ErrInvalid
	}
	if in.Text != "" {
		text := strings.TrimSpace(in.Text)
		if _, follow := parseFollowup(in); follow || in.WorkspaceID != "" || strings.HasPrefix(text, "@") ||
			progress.MatchString(text) || unsafe.MatchString(text) || deletion.MatchString(text) || s.cfg.Model == nil {
			return s.Send(ctx, in)
		}
		if text == "" {
			return out, core.ErrInvalid
		}
	}
	var run *interactiveTurn
	err = s.write(ctx, func(h *thread) error {
		if err := s.life.Err(); err != nil {
			return err
		}
		if err := h.reservedKey(in.Key); err != nil {
			return err
		}
		for _, turn := range h.Turns {
			if turn.Request.Key != in.Key {
				continue
			}
			if in.Text != "" && !turn.Request.matches(in) {
				return core.ErrConflict
			}
			ts, err := s.cfg.Targets(ctx)
			if err != nil {
				return err
			}
			out = turn.Reply
			filter(&out, ts, h.Entries)
			return nil
		}
		if _, used := h.Controls[in.Key]; used {
			return core.ErrConflict
		}
		if h.Active != nil {
			if h.Active.Request.Key != in.Key {
				return core.ErrBusy
			}
			if in.Text != "" && !h.Active.Request.matches(in) {
				return core.ErrConflict
			}
			if h.Active.Owner != s.owner.ID {
				return core.ErrBusy
			}
		} else {
			if in.Text == "" {
				return core.ErrNotFound
			}
			h.Active = &draftTurn{Request: in, Owner: s.owner.ID, Version: 1}
			if err := s.save(ctx, h); err != nil {
				return err
			}
		}
		run = s.attach(h.Active)
		return nil
	})
	if err != nil || run == nil {
		return out, err
	}
	return run.watch(ctx, emit)
}

// The writer owns the current pointer. There is only one producer, even
// when two windows reconnect with the same key at once.
func (s *Service) attach(d *draftTurn) *interactiveTurn {
	if s.current == nil {
		run := &interactiveTurn{preview: d.snapshot(), changed: make(chan struct{})}
		s.current = run
		s.workers.Add(1)
		go s.produce(run)
	}
	return s.current
}

// EditTurn validates both identity and version before accepting a control.
// Both operations invalidate the model result before it can be dispatched.
func (s *Service) EditTurn(ctx context.Context, in Control) (out Preview, err error) {
	if strings.TrimSpace(in.Key) == "" || strings.TrimSpace(in.RunID) == "" || in.Version <= 0 {
		return out, core.ErrInvalid
	}
	switch in.Action {
	case "append":
		if strings.TrimSpace(in.Text) == "" {
			return out, core.ErrInvalid
		}
	case "cancel":
		if in.Text != "" {
			return out, core.ErrInvalid
		}
	default:
		return out, core.ErrInvalid
	}
	err = s.write(ctx, func(h *thread) error {
		if err := s.life.Err(); err != nil {
			return err
		}
		if prior, ok := h.Closed[in.RunID]; ok {
			if prior.Edits[in.Key] != editDigest(in) {
				return core.ErrConflict
			}
			out = Preview{RunID: in.RunID, State: prior.State, Version: prior.Version}
			return nil
		}
		d := h.Active
		if d == nil || d.Request.Key != in.RunID || d.Owner != s.owner.ID {
			return core.ErrConflict
		}
		if prior, ok := d.Edits[in.Key]; ok {
			if prior != in {
				return core.ErrConflict
			}
			out = d.snapshot()
			return nil
		}
		if _, used := h.Controls[in.Key]; used || in.Key == d.Request.Key || h.reservedKey(in.Key) != nil || d.Version != in.Version {
			return core.ErrConflict
		}
		for _, turn := range h.Turns {
			if turn.Request.Key == in.Key {
				return core.ErrConflict
			}
		}
		if in.Action == "append" {
			if d.Request.Supplement != "" {
				d.Request.Supplement += "\n"
			}
			d.Request.Supplement += in.Text
		}
		d.Version++
		if d.Edits == nil {
			d.Edits = make(map[string]Control)
		}
		d.Edits[in.Key] = in
		if in.Action == "cancel" {
			h.closeDraft(d, "Cancelled")
		}
		if err := s.save(ctx, h); err != nil {
			return err
		}
		out = d.snapshot()
		r := s.current
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.cancel != nil {
			r.cancel()
			r.cancel = nil
		}
		if in.Action == "cancel" {
			out.State = "Cancelled"
			r.done, r.err = true, context.Canceled
			s.current = nil
		}
		r.preview = out
		r.preview.Inputs = slices.Clone(out.Inputs)
		r.notify()
		return nil
	})
	return out, err
}

type candidate struct {
	request Request
	reply   Reply
	jobs    []job
	targets []Target
	err     error
}

// Keep the model outside the writer, rechecking the saved draft before
// committing. An edit invalidates the entire proposed dispatch.
func (s *Service) produce(r *interactiveTurn) {
	defer s.workers.Done()
	ctx := s.life
	var ready *candidate
	for {
		var next *candidate
		var history thread
		var generation context.Context
		var cancel context.CancelFunc
		var finished bool
		err := s.write(ctx, func(h *thread) error {
			d := h.Active
			if s.current != r || d == nil {
				return context.Canceled
			}
			if ready != nil && ready.request == d.Request && r.cancel != nil {
				s.current = nil
				finished = true
				if ready.err != nil {
					h.closeDraft(d, "Failed")
					if err := s.save(ctx, h); err != nil {
						return err
					}
					return ready.err
				}
				if err := s.commitDecision(ctx, h, d.Request, ready.targets, ready.reply, ready.jobs); err != nil {
					return err
				}
				ready.reply = h.Turns[len(h.Turns)-1].Reply
				ts, err := s.cfg.Targets(ctx)
				if err != nil {
					return err
				}
				filter(&ready.reply, ts, h.Entries)
				return nil
			}
			next = &candidate{request: d.Request}
			history = *h
			generation, cancel = context.WithCancel(ctx)
			r.cancel = cancel
			return nil
		})
		if err != nil || finished {
			if cancel != nil {
				cancel()
			}
			if err != nil && ctx.Err() == nil {
				s.retireProducer(ctx, r)
			}
			r.mu.Lock()
			if ready != nil && err == nil {
				r.reply = ready.reply
			}
			r.err, r.done = err, true
			r.notify()
			r.mu.Unlock()
			return
		}
		ready = next
		// Authorize targets and send the request against one model selection.
		if router, ok := s.cfg.Model.(interface {
			BotRoute(context.Context) context.Context
		}); ok {
			generation = router.BotRoute(generation)
		}
		ready.targets, ready.err = s.cfg.Targets(generation)
		if ready.err == nil {
			var preview Preview
			publish := func() error {
				r.mu.Lock()
				defer r.mu.Unlock()
				if err := generation.Err(); err != nil {
					return err
				}
				if r.preview.State == "Running" {
					r.preview.Text = preview.Text
					r.preview.ReasoningSummary, r.preview.ReasoningKind = preview.ReasoningSummary, preview.ReasoningKind
					r.notify()
				}
				return nil
			}
			ready.reply, ready.jobs, ready.err = s.decide(generation, ready.request, &history, ready.targets, func(text string) error {
				preview.Text = text
				return publish()
			}, func(text, kind string) error {
				preview.ReasoningSummary, preview.ReasoningKind = text, kind
				return publish()
			})
		}
		cancel()
	}
}

// A writer can fail before its callback starts (or after a failed commit).
// Always detach the dead producer, even if the store is still unavailable.
// A later writer closes the orphaned draft if this store write fails.
func (s *Service) retireProducer(ctx context.Context, r *interactiveTurn) {
	s.writer <- struct{}{}
	if s.current == r {
		s.current = nil
	}
	<-s.writer
	// Do not retry delivery or recover a different turn after an ambiguous
	// commit. Only the abandoned local draft needs a recovery write.
	r.mu.Lock()
	key := r.preview.RunID
	r.mu.Unlock()
	snapshot, err := s.load(ctx)
	if err != nil || snapshot.Active == nil || snapshot.Active.Request.Key != key {
		return
	}
	_ = s.write(ctx, nil)
}
