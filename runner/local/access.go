package local

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local/internal/proc"
	"github.com/superquail/quailharness/runner/local/internal/workspacelock"
)

// TrustedDirectory is an explicit, host-owned grant. Search paths never confer
// filesystem access. Identity is captured at selection and checked on each use.
type TrustedDirectory struct {
	Path     string `json:"path"`
	Access   string `json:"access"`
	Identity string `json:"identity"`
}

func sameLocalPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func localObject(name string, directory bool) (string, string, error) {
	if !filepath.IsAbs(name) || !localVolume(name) || strings.ContainsAny(name, "\x00\r\n") ||
		runtime.GOOS == "windows" && strings.Contains(name[2:], ":") {
		return "", "", core.ErrDenied
	}
	path := filepath.Clean(name)
	if filepath.Dir(path) == path {
		return "", "", core.ErrDenied
	}
	// Reject link traversal, including junctions, rather than authorizing
	// the name shown to a human and opening an unrelated target later.
	for parent := path; filepath.Dir(parent) != parent; parent = filepath.Dir(parent) {
		fi, err := os.Lstat(parent)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || ((directory || parent != path) && !fi.IsDir()) ||
			(!directory && parent == path && !fi.Mode().IsRegular()) {
			return "", "", core.ErrDenied
		}
	}
	real, err := resolvedSearchPath(path)
	if err != nil || !sameLocalPath(real, path) {
		return "", "", core.ErrDenied
	}
	id, err := workspacelock.Identity(real)
	if err != nil {
		return "", "", core.ErrDenied
	}
	return real, id, nil
}

// BindTrustedDirectory is called only from an explicit settings action.
func BindTrustedDirectory(path, access string, privateRoots ...string) (TrustedDirectory, error) {
	if !validDirectoryName(path) || access != "read" && access != "write" {
		return TrustedDirectory{}, core.ErrInvalid
	}
	name, id, err := localObject(path, true)
	if err != nil {
		return TrustedDirectory{}, err
	}
	home, _ := os.UserHomeDir()
	if home != "" && checkpointInside(name, home) {
		return TrustedDirectory{}, core.ErrDenied
	}
	for _, root := range privateRoots {
		if root != "" && (checkpointInside(name, root) || checkpointInside(root, name)) {
			return TrustedDirectory{}, core.ErrDenied
		}
	}
	return TrustedDirectory{Path: name, Access: access, Identity: id}, nil
}

func (d TrustedDirectory) valid() bool {
	if d.Identity == "" || d.Access != "read" && d.Access != "write" {
		return false
	}
	p, id, err := localObject(d.Path, true)
	return err == nil && sameLocalPath(d.Path, p) && id == d.Identity
}

func (r *Runner) trustedFor(path string) bool {
	for _, d := range r.cfg.Environment.Trusted {
		if checkpointInside(d.Path, path) && d.valid() {
			return true
		}
	}
	return false
}

// ReadTarget contains metadata only. It never grants access to a parent
// directory, other paths, child agents or a shell process.
type ReadTarget struct {
	Path, Identity, RootIdentity string
	Trusted                      bool
}

// LocalFileTools opts into host-native paths relative to the routed task root.
func (*Runner) LocalFileTools() {}

// PrepareRead recognizes external single-file requests on the main local
// checkout only. Invalid targets and invalid identities fail closed.
func (r *Runner) PrepareRead(ctx context.Context, tc core.ToolContext) (ReadTarget, bool, error) {
	var in struct{ Path string }
	if tc.Call.Tool.Name != "read_file" && tc.Call.Tool.Name != "read_image" ||
		json.Unmarshal(tc.Call.Args, &in) != nil || in.Path == "" || filepath.IsLocal(in.Path) {
		return ReadTarget{}, false, nil
	}
	if _, err := core.LocalFilePath(tc.Root, in.Path); err == nil {
		return ReadTarget{}, false, nil
	}
	if tc.Mode != core.WorkspaceWrite || tc.Workspace != (core.WorkspaceRef{}) || r.WorktreesEnabled() || r.cfg.Copies || r.cfg.Sandbox {
		return ReadTarget{}, true, core.ErrDenied
	}
	if err := r.validateContext(ctx, tc); err != nil {
		return ReadTarget{}, true, err
	}
	view, err := r.withPreferences(ctx)
	if err != nil {
		return ReadTarget{}, true, err
	}
	if !core.OrdinaryAbsoluteFile(in.Path) {
		return ReadTarget{}, true, core.ErrDenied
	}
	path, id, err := localObject(in.Path, false)
	if err != nil {
		return ReadTarget{}, true, err
	}
	if view.cfg.PrivateRoot != "" && checkpointInside(view.cfg.PrivateRoot, path) || view.cfg.StateDir != "" && checkpointInside(view.cfg.StateDir, path) {
		return ReadTarget{}, true, core.ErrDenied
	}
	rootID, err := workspacelock.Identity(view.cfg.Root)
	if err != nil {
		return ReadTarget{}, true, core.ErrDenied
	}
	return ReadTarget{Path: path, Identity: id, RootIdentity: rootID, Trusted: checkpointInside(view.cfg.Root, path) || view.trustedFor(path)}, true, nil
}

// ReadApproved is a trusted-host entry point. Recheck the pinned handle before
// reading a single byte; never pass a directory capability to the tool.
func (r *Runner) ReadApproved(ctx context.Context, tc core.ToolContext, expected ReadTarget) (json.RawMessage, error) {
	if err := r.begin(ctx); err != nil {
		return nil, err
	}
	defer r.workers.Done()
	target, ok, err := r.PrepareRead(ctx, tc)
	if err != nil || !ok || target != expected {
		return nil, core.ErrConflict
	}
	dir, err := os.OpenRoot(filepath.Dir(target.Path))
	if err != nil {
		return nil, core.ErrDenied
	}
	defer dir.Close()
	f, err := dir.Open(filepath.Base(target.Path))
	if err != nil {
		return nil, core.ErrDenied
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, core.ErrDenied
	}
	if st.Size() > core.MaxToolBytes {
		return nil, core.ErrLimit
	}
	id, err := workspacelock.HandleIdentity(f)
	if err != nil || id != expected.Identity {
		return nil, core.ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(f, core.MaxToolBytes+1))
	if err != nil {
		return nil, core.ErrDenied
	}
	return core.RenderFileRead(tc.Call, body)
}

func (r *Runner) sandboxDirectories() []proc.DirectoryAccess {
	var result []proc.DirectoryAccess
	for _, d := range r.cfg.Environment.Trusted {
		if !d.valid() || checkpointInside(d.Path, r.cfg.Root) || checkpointInside(r.cfg.Root, d.Path) {
			continue
		}
		if r.cfg.PrivateRoot != "" && (checkpointInside(d.Path, r.cfg.PrivateRoot) || checkpointInside(r.cfg.PrivateRoot, d.Path)) {
			continue
		}
		result = append(result, proc.DirectoryAccess{Path: d.Path, Identity: d.Identity, Write: d.Access == "write"})
	}
	return result
}
