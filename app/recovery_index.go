package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	entsql "entgo.io/ent/dialect/sql"

	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/app/internal/store/ent/record"
	"github.com/superquail/quailharness/app/internal/store/ent/run"
)

// LocalRecoveryCandidate 返回待恢复索引的文件身份，空闲时返回 nil。探测不领取任务、
// 修改归属或重放请求。Open 在写事务内重新核实最新归属和执行条件。
func LocalRecoveryCandidate(ctx context.Context, dir string) (os.FileInfo, error) {
	owners := make(map[string]bool)
	file, err := store.ReadIndex(ctx, dir, func(tx *store.Tx) error {
		clear(owners)
		return recoveryOwners(tx, owners)
	})
	if errors.Is(err, store.ErrIndexAbsent) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Probe leases outside the SQL snapshot. Owner.Alive is reserved for the
	// engine because it can remove abandoned lease files.
	pending := false
	for id := range owners {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if id == "" {
			pending = true
			continue
		}
		active, err := store.OwnerActive(dir, id)
		if err != nil {
			return nil, errors.Join(store.ErrIndexUnavailable, err)
		}
		pending = pending || !active
	}
	if !pending {
		return nil, nil
	}
	return file, nil
}

// Only the headers used by Engine.recover, recoverJobs and Approvals.Pending
// are decoded. Completed calls can contain large command output. Filter those
// in SQLite before crossing the driver boundary, without reading any JSONL.
func recoveryOwners(tx *store.Tx, owners map[string]bool) error {
	ctx := tx.Ctx
	runs := make(map[string]bool)
	ids, err := tx.Client.Run.Query().Where(run.StateNotIn("Succeeded", "Partial", "Failed", "Cancelled", "Unknown")).IDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		runs[id] = true
	}
	frames, err := tx.Client.Record.Query().Where(record.BucketEQ("frames")).Select(record.FieldRecordKey).Strings(ctx)
	if err != nil {
		return err
	}
	unmatched := make(map[string]bool, len(frames))
	for _, id := range frames {
		unmatched[id] = true
	}
	for _, bucket := range []string{"tasks", "instances", "tool_calls", "jobs", "approvals"} {
		query := tx.Client.Record.Query().Where(record.BucketEQ(bucket))
		query.Where(func(s *entsql.Selector) {
			data := "CAST(" + s.C(record.FieldData) + " AS TEXT)"
			state := "coalesce(json_extract(" + data + ", '$.State'), '')"
			switch bucket {
			case "tasks", "instances":
				s.Where(entsql.ExprP(state + " NOT IN ('Succeeded', 'Partial', 'Failed', 'Cancelled', 'Unknown')"))
			case "tool_calls":
				s.Where(entsql.ExprP("coalesce(json_extract(" + data + ", '$.Result.State'), '') IN ('Running', 'Pending', '')"))
			case "jobs":
				s.Where(entsql.ExprP("json_extract(" + data + ", '$.Managed') = 1"))
			case "approvals":
				s.Where(entsql.ExprP(state + " IN ('Pending', '')"))
			}
		})
		var rows []struct {
			Key  string `sql:"record_key"`
			Data []byte
		}
		if err := query.Select(record.FieldRecordKey, record.FieldData).Scan(ctx, &rows); err != nil {
			return err
		}
		for _, row := range rows {
			var h struct {
				RunID, State, Role, OwnerID string
				HostSpawn, Managed          bool
				Result                      struct{ State string }
			}
			if err := json.Unmarshal(row.Data, &h); err != nil {
				return errors.Join(store.ErrIndexUnavailable, err)
			}
			switch bucket {
			case "tasks":
				delete(unmatched, row.Key)
				if h.Role == "" || terminal(h.State) { // Manual progress rows have no worker.
					continue
				}
			case "instances":
				if terminal(h.State) {
					continue
				}
			case "tool_calls":
				if h.Result.State != "Running" && !(h.HostSpawn && h.Result.State == "Pending") {
					continue
				}
			case "jobs":
				if h.Managed && !jobFinished(h.State) && h.State != "Unknown" {
					owners[h.OwnerID] = true
				}
				continue
			case "approvals":
				if h.State != "Pending" {
					continue
				}
			}
			runs[h.RunID] = true
		}
	}
	// A stranded frame may be the only surviving evidence of a dispatch.
	// Keep its run's lease in the decision even if its task is terminal.
	for taskID := range unmatched {
		raw, ok, err := tx.RecordGet("tasks", taskID)
		var task struct{ RunID string }
		if err != nil || !ok || json.Unmarshal(raw, &task) != nil || task.RunID == "" {
			return errors.Join(store.ErrIndexUnavailable, err)
		}
		runs[task.RunID] = true
	}
	leases, err := tx.RecordList("run_owners")
	if err != nil {
		return err
	}
	for runID := range runs {
		var owner string
		if data, exists := leases[runID]; exists {
			if err := json.Unmarshal(data, &owner); err != nil || owner == "" {
				return errors.Join(store.ErrIndexUnavailable, err)
			}
		}
		owners[owner] = true
	}
	return nil
}
