package bot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/internal/store"
	"github.com/superquail/quailharness/core"
)

type Service struct {
	cfg      Config
	db       app.Store
	root     *os.Root
	owner    *store.Owner
	writer   chan struct{}
	life     context.Context
	shutdown context.CancelFunc
	workers  sync.WaitGroup
	current  *interactiveTurn // protected by writer
}

type entry struct {
	Item   Item
	Target Target
	Text   string
}
type operation struct {
	Input      Control
	Message    *Request `json:",omitempty"`
	RunVersion int64
	Result     Item
	Failed     string
}
type thread struct {
	Active   *draftTurn             `json:",omitempty"`
	Closed   map[string]turnReceipt `json:",omitempty"`
	Turns    []Turn
	Entries  []entry
	Controls map[string]operation
	Pending  string
}

func Open(ctx context.Context, cfg Config) (*Service, error) {
	if cfg.DataDir == "" || cfg.Engine == nil || cfg.Targets == nil || cfg.MaxActive < 0 || !fits(cfg.TotalBudget, cfg.TotalBudget) {
		return nil, core.ErrInvalid
	}
	dir := filepath.Join(cfg.DataDir, "bot", fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Principal))))
	db, err := app.OpenSQLite(ctx, dir)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, db: db, writer: make(chan struct{}, 1)}
	s.life, s.shutdown = context.WithCancel(context.Background())
	s.root, err = os.OpenRoot(dir)
	if err == nil {
		s.owner, err = store.NewOwner(s.root)
	}
	if err == nil {
		err = s.write(ctx, nil)
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}
func (s *Service) Close() error {
	s.shutdown()
	// Synchronize with admission before waiting for the last worker to exit.
	s.writer <- struct{}{}
	<-s.writer
	s.workers.Wait()
	s.writer <- struct{}{}
	defer func() { <-s.writer }()
	var err error
	if s.owner != nil {
		err = s.owner.Close()
		s.owner = nil
	}
	if s.root != nil {
		err = errors.Join(err, s.root.Close())
		s.root = nil
	}
	return errors.Join(err, s.db.(io.Closer).Close())
}
func (s *Service) load(ctx context.Context) (thread, error) {
	h := thread{Controls: map[string]operation{}}
	err := s.db.View(ctx, func(r app.Reader) error {
		b, err := r.Get("bot", "thread")
		if errors.Is(err, core.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return json.Unmarshal(b, &h)
	})
	return h, err
}
func (s *Service) save(ctx context.Context, h *thread) error {
	return s.saveItem(ctx, h, Item{})
}

func (s *Service) saveItem(ctx context.Context, h *thread, item Item) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err = s.db.Update(ctx, func(tx app.Transaction) error { return tx.Put("bot", "thread", b) }); err != nil {
		return err
	}
	if notify := s.cfg.OnChange; notify != nil {
		notify(item.WorkspaceID, item.SessionID)
	}
	return nil
}

// Serialize admission and handoff across processes, without holding a SQLite
// transaction while contacting a workspace. A dead writer releases its OS lock.
func (s *Service) write(ctx context.Context, fn func(*thread) error) (err error) {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case s.writer <- struct{}{}:
		defer func() { <-s.writer }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.owner == nil {
		return os.ErrClosed
	}
	for {
		err = s.db.Update(ctx, func(tx app.Transaction) error {
			b, err := tx.Get("bot", "writer")
			if err == nil && string(b) != s.owner.ID {
				alive, err := s.owner.Alive(string(b))
				if err != nil {
					return err
				}
				if alive {
					return core.ErrBusy
				}
			} else if err != nil && !errors.Is(err, core.ErrNotFound) {
				return err
			}
			return tx.Put("bot", "writer", []byte(s.owner.ID))
		})
		if !errors.Is(err, core.ErrBusy) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, s.db.Update(context.WithoutCancel(ctx), func(tx app.Transaction) error { return tx.Delete("bot", "writer") }))
	}()
	h, err := s.load(ctx)
	if err != nil {
		return err
	}
	if h.Pending != "" {
		if err = s.finishControl(ctx, &h); err != nil {
			return err
		}
	}
	if n := len(h.Turns); n > 0 && !h.Turns[n-1].Stopped && h.Turns[n-1].Reply.Text == "" {
		if err = s.deliver(ctx, &h); err != nil {
			return err
		}
	}
	// Another process may have lost its worker since this service opened.
	// Retire that draft before checking keys, including on a fresh send.
	if err := s.recoverTurn(ctx, &h); err != nil || fn == nil {
		return err
	}
	return fn(&h)
}

func (s *Service) History(ctx context.Context) ([]Turn, error) {
	h, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	targets, err := s.cfg.Targets(ctx)
	if err != nil {
		return nil, err
	}
	for i := range h.Turns {
		filter(&h.Turns[i].Reply, targets, h.Entries)
	}
	return h.Turns, nil
}
