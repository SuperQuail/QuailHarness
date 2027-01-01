package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/superquail/quailharness/core"
)

const (
	localNodeID     = "core/node"
	defaultPolicyID = "core/default"
)

type toolRecord struct {
	Name, Version, SchemaHash string
}

// ErrToolSchemaConflict identifies a changed schema registered with the same
// tool revision. It also matches core.ErrConflict.
var ErrToolSchemaConflict = fmt.Errorf("%w: tool schema changed without new revision", core.ErrConflict)

func attemptKey(t taskRow) string { return fmt.Sprintf("%s/%d", t.ID, max(1, t.Attempt)) }

func leaseKey(t taskRow) string { return "lease/" + attemptKey(t) }

func toolKey(t core.ToolRef) string { return string(raw([]string{t.Name, t.Version})) }

func ensureTool(tx Transaction, d core.ToolDef) error {
	if len(d.Schema) == 0 {
		return core.ErrInvalid
	}
	id := toolKey(d.Ref)
	hash := digest(d.Schema)
	if existing, err := get[toolRecord](tx, "tools", id); err == nil {
		if existing.SchemaHash != hash {
			return fmt.Errorf("%w: %s", ErrToolSchemaConflict, d.Ref.Name)
		}
		return nil
	} else if !errors.Is(err, core.ErrNotFound) {
		return err
	}
	return put(tx, "tools", id, toolRecord{Name: d.Ref.Name, Version: d.Ref.Version, SchemaHash: hash})
}

func (e *Engine) registerCatalog(ctx context.Context) error {
	if len(e.defs) == 0 {
		return nil
	}
	var conflicts []core.ToolRef
	err := e.update(ctx, func(tx Transaction) error {
		for _, d := range e.defs {
			if err := ensureTool(tx, d); err != nil {
				if errors.Is(err, ErrToolSchemaConflict) || isFormatError(err) {
					// Keep the original registration intact. Only sessions
					// depending on this definition lose execution capability.
					conflicts = append(conflicts, d.Ref)
					continue
				}
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, ref := range conflicts {
		delete(e.defs, ref)
		delete(e.handlers, ref)
	}
	return nil
}

func recordAttempt(tx Transaction, t taskRow) error {
	if t.Role == "" {
		return nil
	}
	a, l := attemptKey(t), leaseKey(t)
	attempt := Attempt{ID: a, TaskID: t.ID, Number: max(1, t.Attempt), State: t.State}
	if err := put(tx, "attempts", a, attempt); err != nil {
		return err
	}
	lease, err := get[ExecutionLease](tx, "leases", l)
	if errors.Is(err, core.ErrNotFound) {
		limit := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
		ref, version := "task/"+t.ID, strconv.Itoa(max(1, t.Attempt))
		if t.Workspace.ID != "" {
			ref, version = t.Workspace.ID, t.Workspace.Version
			if err = reserveWorkspace(tx, t); err != nil {
				return err
			}
		}
		if deadline := taskDeadline(runRow{}, t); !deadline.IsZero() {
			limit = deadline
		}
		lease = ExecutionLease{
			ID: l, AttemptID: a, NodeID: nodeFor(t), Mode: t.Mode,
			Epoch: int64(max(1, t.Attempt)), ResourceRef: ref, ResourceVersion: version, ExpiresAt: limit,
		}
		if terminal(t.State) {
			ts := now()
			lease.RevokedAt = &ts
		}
		return put(tx, "leases", l, lease)
	} else if err != nil {
		return err
	}
	if terminal(t.State) && lease.RevokedAt == nil {
		ts := now()
		lease.RevokedAt = &ts
		return put(tx, "leases", l, lease)
	}
	return nil
}
