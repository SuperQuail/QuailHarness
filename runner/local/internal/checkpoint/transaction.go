package checkpoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
)

// A pending record is the rollback decision until the final verification succeeds.
type transaction struct {
	Version       int
	From, To, Key string
}

func (w *workspace) begin(from, to string) error {
	b, err := json.Marshal(transaction{1, from, to, w.journal})
	if err != nil {
		return err
	}
	return publish(w.objects, w.journal, append([]byte(digest(b)), b...), 0600, false, nil)
}
func (s *Store) apply(ctx context.Context, name string, p Plan, resolutions map[string][]byte, opts Options) (Snapshot, error) {
	target, err := s.Preview(ctx, p, resolutions)
	if err != nil {
		return Snapshot{}, err
	}
	out, err := s.load(target.ID)
	if err != nil {
		return Snapshot{}, err
	}
	w, err := s.workspace(ctx, name, opts)
	if err != nil {
		return Snapshot{}, err
	}
	defer w.close()
	live, err := w.scan(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	saved, err := s.save(live)
	if err != nil {
		return Snapshot{}, err
	}
	if saved.ID != p.Current {
		return Snapshot{}, errors.New("stale checkpoint plan")
	}
	return w.commit(ctx, live, out)
}
func (w *workspace) commit(ctx context.Context, live, out tree) (Snapshot, error) {
	if _, err := w.objects.Lstat(w.journal); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return Snapshot{}, err
		}
		return Snapshot{}, errors.New("pending checkpoint transaction requires recovery")
	}
	before, err := w.save(live)
	if err != nil {
		return Snapshot{}, err
	}
	after, err := w.save(out)
	if err != nil {
		return Snapshot{}, err
	}
	if before == after {
		return after, nil
	}
	if err = w.preflight(ctx, live, out); err != nil {
		return Snapshot{}, err
	}
	if err = w.begin(before.ID, after.ID); err != nil {
		return Snapshot{}, err
	}
	if err = w.transition(ctx, live, out); err == nil {
		var actual tree
		actual, err = w.scan(ctx)
		if err == nil && !maps.Equal(actual, out) {
			err = errors.New("post-write checkpoint mismatch")
		}
	}
	if err == nil {
		err = w.objects.Remove(w.journal)
	}
	if err != nil {
		return Snapshot{}, errors.Join(err, w.rollback(context.WithoutCancel(ctx), live, out))
	}
	return after, nil
}
func (w *workspace) check(p string, want entry) error {
	if w.skip(p) {
		return fmt.Errorf("protected checkpoint path %s", p)
	}
	got, err := w.inspect(p, false)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("checkpoint path changed: %s", p)
	}
	return nil
}
func (w *workspace) preflight(ctx context.Context, from, to tree) error {
	verified := map[string]bool{}
	for _, c := range diff(from, to) {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := c.Path
		if err := w.check(p, from[p]); err != nil {
			return err
		}
		if c.Before != "" && c.After != "" && (c.Before == directory) != (c.After == directory) {
			return fmt.Errorf("file/directory replacement requires separate operations: %s", p)
		}
		if c.Before == directory && c.After == "" {
			children, err := fs.ReadDir(w.root.FS(), p)
			if err != nil {
				return err
			}
			for _, child := range children {
				if _, ok := from[p+"/"+child.Name()]; !ok {
					return fmt.Errorf("untracked child in %s", p)
				}
			}
		}
		for _, hash := range []string{c.Before, c.After} {
			if hash != "" && hash != directory && !verified[hash] {
				verified[hash] = true
				if _, err := w.get("blob-", hash); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (w *workspace) transition(ctx context.Context, from, to tree) error {
	changes := diff(from, to)
	// Remove leaves first. Create parents first and finalize directory modes last.
	for _, c := range slices.Backward(changes) {
		if c.After != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := w.check(c.Path, from[c.Path]); err != nil {
			return err
		}
		if err := w.root.Remove(c.Path); err != nil {
			return err
		}
	}
	for _, c := range changes {
		if c.After == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		p := c.Path
		check := func() error { return w.check(p, from[p]) }
		if err := check(); err != nil {
			return err
		}
		if c.After == directory {
			if c.Before == "" {
				if err := w.root.Mkdir(p, 0700); err != nil {
					return err
				}
			}
			continue
		}
		data, err := w.get("blob-", c.After)
		if err != nil {
			return err
		}
		if err = publish(w.root, p, data, fs.FileMode(c.AfterMode), c.Before != "", check); err != nil {
			return err
		}
	}
	for _, c := range slices.Backward(changes) {
		if c.After != directory {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		p := c.Path
		expected := from[p]
		if c.Before == "" {
			expected = newDirectory()
		}
		if err := w.check(p, expected); err != nil {
			return err
		}
		if expected.Mode == c.AfterMode {
			continue
		}
		f, err := w.root.Open(p)
		if err != nil {
			return err
		}
		err = f.Chmod(fs.FileMode(c.AfterMode))
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
func (s *Store) recover(ctx context.Context, name string, opts Options) error {
	w, err := s.workspace(ctx, name, opts)
	if err != nil {
		return err
	}
	defer w.close()
	data, err := regular(w.objects, w.journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var tx transaction
	if len(data) < 64 || string(data[:64]) != digest(data[64:]) || json.Unmarshal(data[64:], &tx) != nil || tx.Version != 1 || tx.Key != w.journal {
		return errors.New("invalid checkpoint journal")
	}
	from, err := s.load(tx.From)
	if err != nil {
		return err
	}
	if !from.partial() {
		w.opts.AutoLimit = 0
	}
	to, err := s.load(tx.To)
	if err != nil {
		return err
	}
	return w.rollback(ctx, from, to)
}

// Only restore paths still matching a known transaction state. Leave external edits
// and the journal intact on divergence, so a future recovery can safely retry.
func (w *workspace) rollback(ctx context.Context, from, to tree) error {
	live, err := w.scan(ctx)
	if err != nil {
		return err
	}
	restore := maps.Clone(live)
	for _, c := range diff(from, to) {
		p := c.Path
		if w.skip(p) {
			return fmt.Errorf("protected recovery path %s", p)
		}
		e := live[p]
		if e == from[p] {
			continue
		}
		if e != to[p] && !(c.Before == "" && c.After == directory && e == newDirectory()) {
			return fmt.Errorf("external edit prevents recovery: %s", p)
		}
		if c.Before == "" {
			delete(restore, p)
		} else {
			restore[p] = from[p]
		}
	}
	if err = restore.validate(); err != nil {
		return err
	}
	if err = w.preflight(ctx, live, restore); err != nil {
		return err
	}
	if err = w.transition(ctx, live, restore); err != nil {
		return err
	}
	actual, err := w.scan(ctx)
	if err != nil {
		return err
	}
	if !maps.Equal(actual, restore) {
		return errors.New("checkpoint recovery mismatch")
	}
	return w.objects.Remove(w.journal)
}
