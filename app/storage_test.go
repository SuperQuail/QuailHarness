package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/superquail/quailharness/core"
)

func openTestSQLite(t *testing.T, dir string) Store {
	t.Helper()
	s, err := OpenSQLite(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.(io.Closer).Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestStoreContract(t *testing.T) {
	for _, backend := range []string{"memory", "sqlite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			s := NewMemoryStore()
			if backend == "sqlite" {
				s = openTestSQLite(t, t.TempDir())
			}
			const bucket = "s'1"
			const key = "same"
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			assertRead := func(r Reader, bucket, want string) {
				t.Helper()
				got, err := r.Get(bucket, key)
				must(err)
				if string(got) != want {
					t.Fatalf("got %q, want %q", got, want)
				}
				got[0]++
			}
			var escaped Transaction
			must(s.Update(ctx, func(tx Transaction) error {
				escaped = tx
				data := []byte("alpha")
				must(tx.Put(bucket, key, data))
				must(tx.Put("other", key, []byte("beta")))
				must(tx.Put(bucket, "empty", nil))
				data[0]++
				assertRead(tx, bucket, "alpha")
				return nil
			}))
			if err := escaped.Delete(bucket, key); err == nil {
				t.Fatal("write after transaction")
			}
			abort := errors.New("reject")
			err := s.Update(ctx, func(tx Transaction) error {
				must(tx.Put(bucket, key, []byte("changed")))
				assertRead(tx, bucket, "changed")
				must(tx.Delete(bucket, key))
				if _, err := tx.Get(bucket, key); !errors.Is(err, core.ErrNotFound) {
					t.Fatalf("deleted key: %v", err)
				}
				return abort
			})
			if !errors.Is(err, abort) {
				t.Fatalf("rollback: %v", err)
			}
			canceled, cancel := context.WithCancel(ctx)
			defer cancel()
			err = s.Update(canceled, func(tx Transaction) error {
				must(tx.Delete(bucket, key))
				cancel()
				return nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			must(s.View(ctx, func(r Reader) error {
				if _, writable := r.(Transaction); writable {
					t.Fatal("read-only callback exposes writes")
				}
				all, err := r.List(bucket)
				must(err)
				if len(all) != 2 || string(all[key]) != "alpha" {
					t.Fatalf("unexpected snapshot: %v", all)
				}
				all[key][0]++
				delete(all, "empty")
				_, err = r.Get(bucket, "empty")
				must(err)
				assertRead(r, bucket, "alpha")
				assertRead(r, "other", "beta")
				return nil
			}))
		})
	}
}

func TestStoreConcurrentUpdates(t *testing.T) {
	for _, s := range []Store{NewMemoryStore(), openTestSQLite(t, t.TempDir())} {
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				err := s.Update(t.Context(), func(tx Transaction) error {
					current, err := tx.Get("myapp.runs", "count")
					if err != nil && !errors.Is(err, core.ErrNotFound) {
						return err
					}
					n, _ := strconv.Atoi(string(current))
					return tx.Put("myapp.runs", "count", []byte(strconv.Itoa(n+1)))
				})
				if err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if err := s.View(t.Context(), func(r Reader) error {
			v, err := r.Get("myapp.runs", "count")
			if string(v) != "12" {
				t.Errorf("lost update: %q", v)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSQLiteRejectsInvalidCoreRecords(t *testing.T) {
	s := openTestSQLite(t, t.TempDir())
	for _, value := range []string{"saved", "null", "[]"} {
		err := s.Update(t.Context(), func(tx Transaction) error {
			return tx.Put("sessions", "s", []byte(value))
		})
		if !errors.Is(err, core.ErrInvalid) {
			t.Fatalf("invalid session %q: %v", value, err)
		}
	}
}

func TestSQLiteSharedDirectoryAndReopen(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "会话 #1 % test")
	s := openTestSQLite(t, dir)
	peer := openTestSQLite(t, dir)

	if err := s.Update(ctx, func(tx Transaction) error {
		return tx.Put("myapp.sessions", "s", []byte("saved"))
	}); err != nil {
		t.Fatal(err)
	}
	if err := peer.View(ctx, func(r Reader) error {
		data, err := r.Get("myapp.sessions", "s")
		if string(data) != "saved" {
			t.Errorf("peer: %q", data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.(io.Closer).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "quail.db")); err != nil {
		t.Fatal(err)
	}
	reopened := openTestSQLite(t, dir)
	if err := reopened.View(ctx, func(r Reader) error {
		data, err := r.Get("myapp.sessions", "s")
		if string(data) != "saved" {
			t.Errorf("lost value: %q", data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
