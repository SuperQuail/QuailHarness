package workbench

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/settings"
	"github.com/superquail/quailharness/runner/local"
)

var errTrustedDirectory = errors.New("请选择已有的本机目录，不能是链接、用户主目录、工作区、应用数据目录或与其他授权重叠的目录")

// A generic settings edit cannot silently mutate filesystem permissions.
// A confirmed edit can add or revoke precisely one directory. Never trust
// an identity supplied by the client for a newly selected path.
func (h *host) checkTrustedChange(ctx context.Context, q *request) error {
	store := h.store()
	if store == nil {
		return errSettings
	}
	snapshot := store.Snapshot()
	if snapshot.Version != q.Version {
		return settings.ErrConflict
	}
	prev := snapshot.Document.Preferences.Environment.LocalPreferences().Environment.Trusted
	prefs := q.Document.Preferences.Environment
	var next []local.TrustedDirectory
	if prefs != nil {
		next = prefs.Trusted
	}
	if slices.Equal(prev, next) {
		return nil
	}
	if q.Decision != "trusted_directory" || prefs == nil {
		return core.ErrDenied
	}
	if len(prev) == len(next)+1 {
		for i := range prev {
			if slices.Equal(prev[:i], next[:i]) && slices.Equal(prev[i+1:], next[i:]) {
				return nil
			}
		}
		return core.ErrDenied
	}
	if len(next) != len(prev)+1 || !slices.Equal(prev, next[:len(prev)]) {
		return core.ErrDenied
	}
	d := next[len(prev)]
	if d.Identity != "" {
		return core.ErrDenied
	}
	spaces, err := h.manager.ListWorkspaces(ctx)
	if err != nil {
		return err
	}
	data, err := filepath.Abs(h.dataDir)
	if err != nil {
		return err
	}
	exclude := []string{data}
	for _, w := range spaces {
		if w.Host == "" {
			exclude = append(exclude, w.Root)
		}
	}
	for _, other := range prev {
		exclude = append(exclude, other.Path)
	}
	bound, err := local.BindTrustedDirectory(strings.TrimSpace(d.Path), d.Access, exclude...)
	if err != nil {
		return errTrustedDirectory
	}
	next[len(prev)] = bound
	return nil
}
