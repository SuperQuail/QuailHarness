package bot

import (
	"context"
	"errors"
	"strings"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/core"
)

func (h *thread) find(id string) *entry {
	for i := range h.Entries {
		if h.Entries[i].Item.ID == id {
			return &h.Entries[i]
		}
	}
	return nil
}
func (s *Service) Control(ctx context.Context, in Control) (out Item, err error) {
	if strings.TrimSpace(in.Key) == "" || in.ItemID == "" || in.Version <= 0 {
		return out, core.ErrInvalid
	}
	switch in.Action {
	case "append":
		if strings.TrimSpace(in.Text) == "" {
			return out, core.ErrInvalid
		}
	case "cancel", "takeover", "handback":
	default:
		return out, core.ErrInvalid
	}
	err = s.write(ctx, func(h *thread) error {
		if h.reservedKey(in.Key) != nil || h.Active != nil && h.Active.Request.Key == in.Key {
			return core.ErrConflict
		}
		for _, turn := range h.Turns {
			if turn.Request.Key == in.Key {
				return core.ErrConflict
			}
		}
		e := h.find(in.ItemID)
		if e == nil {
			return core.ErrNotFound
		}
		ts, err := s.cfg.Targets(ctx)
		if err != nil {
			return err
		}
		if !e.authorized(ts, "view") || !e.authorized(ts, in.Action) {
			return core.ErrConflict
		}
		out = e.Item
		op, ok := h.Controls[in.Key]
		if ok {
			if op.Input != in {
				return core.ErrConflict
			}
		} else {
			if err = s.startControl(ctx, h, *e, in, nil); err != nil {
				return err
			}
			op = h.Controls[in.Key]
		}
		out = op.Result
		if op.Failed != "" {
			return core.ErrConflict
		}
		return nil
	})
	return out, err
}

// Both callers hold the thread writer and have checked the key and permissions.
func (s *Service) startControl(ctx context.Context, h *thread, e entry, in Control, msg *Request) error {
	it := e.Item
	if it.RunID == "" || it.Version != in.Version || in.RunID != "" && it.RunID != in.RunID || (it.Owner == "user") != (in.Action == "handback") {
		return core.ErrConflict
	}
	eng, err := s.engine(ctx, it.WorkspaceID)
	if err != nil {
		return err
	}
	run, err := eng.Runs().Status(ctx, it.RunID)
	if err != nil {
		return err
	}
	if run.SessionID != it.SessionID || run.TaskID != it.TaskID {
		return core.ErrConflict
	}
	h.Controls[in.Key] = operation{Input: in, RunVersion: run.Version, Message: msg}
	h.Pending = in.Key
	if err = s.save(ctx, h); err != nil {
		return err
	}
	return s.finishControl(ctx, h)
}

// Persist the exact run version before calling Runs. A retry after a crash
// reuses that version and key even if the target already applied the operation.
func (s *Service) finishControl(ctx context.Context, h *thread) error {
	op := h.Controls[h.Pending]
	in := op.Input
	e := h.find(in.ItemID)
	if e == nil {
		return core.ErrNotFound
	}
	ts, err := s.cfg.Targets(ctx)
	if err != nil {
		return err
	}
	it := e.Item
	writeRevoked := in.Action == "append" && it.Mode == core.WorkspaceWrite && target(ts, it.WorkspaceID).Mode != core.WorkspaceWrite
	if !e.authorized(ts, in.Action) || !e.authorized(ts, "view") || it.Version != in.Version || writeRevoked {
		err = core.ErrConflict
	} else {
		var eng *app.Engine
		eng, err = s.engine(ctx, it.WorkspaceID)
		if err == nil {
			runs := eng.Runs()
			opts := []app.Option{app.Key("bot.control." + it.ID + "." + in.Key), app.Expect(op.RunVersion)}
			switch in.Action {
			case "takeover", "handback":
				_, err = runs.Status(ctx, it.RunID)
				if in.Action == "takeover" {
					it.Owner = "user"
				} else {
					it.Owner = "bot"
				}
			case "append":
				_, err = runs.Append(ctx, it.RunID, in.Text, opts...)
			case "cancel":
				_, err = runs.Cancel(ctx, it.RunID, in.Text, opts...)
			default:
				err = core.ErrInvalid
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		op.Failed = "操作未确认"
	} else {
		it.Version++
		e.Item = it
		e.Item = s.status(ctx, *e, ts)
	}
	op.Result = e.Item
	if op.Message != nil {
		h.Turns = append(h.Turns, Turn{Request: *op.Message, Reply: controlReply(op)})
		op.Message = nil
	}
	h.Controls[h.Pending] = op
	h.Pending = ""
	if op.Failed == "" {
		return s.saveItem(ctx, h, it)
	}
	return s.save(ctx, h)
}
