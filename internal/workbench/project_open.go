package workbench

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	catalog "github.com/superquail/quailharness/app/workbench"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/hostexec"
	"github.com/superquail/quailharness/internal/sshtarget"
)

var (
	errCloneProject = errors.New("project clone failed")
	cloneLabel      = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	cloneSegment    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,254}$`)
	cloneDevice     = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)
)

// Only the trusted host action can clone. Never pass this capability to a runner.
func (h *host) cloneProject(ctx context.Context, q request) (object, error) {
	return h.cloneProjectWith(ctx, q, net.DefaultResolver.LookupNetIP, (*exec.Cmd).Run)
}

type cloneLookup func(context.Context, string, string) ([]netip.Addr, error)

func (h *host) cloneProjectWith(ctx context.Context, q request, lookup cloneLookup, run func(*exec.Cmd) error) (object, error) {
	if !h.allowsWrite() {
		return nil, core.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	domain, name := cloneSource(q.URL)
	if name == "" || q.Host != "" || h.dataDir == "" || h.manager == nil {
		return nil, errCloneProject
	}
	parent, err := cloneParent(q.Root, name, h.dataDir)
	if err != nil {
		return nil, errCloneProject
	}
	defer parent.Close()
	target := filepath.Join(parent.Name(), name)
	if _, err := parent.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		return nil, errCloneProject
	}
	if q.ProjectID != "" {
		projects, err := h.manager.ListProjects(ctx)
		if err != nil || !slices.ContainsFunc(projects, func(p catalog.Project) bool { return p.ID == q.ProjectID }) {
			return nil, core.ErrNotFound
		}
	}
	workspaces, err := h.manager.ListWorkspaces(ctx)
	if err != nil {
		return nil, errCloneProject
	}
	for _, w := range workspaces {
		if w.Host == "" && (cloneContains(w.Root, target) || cloneContains(target, w.Root)) {
			return nil, errCloneProject
		}
	}

	resolve, err := cloneResolve(ctx, domain, lookup)
	if err != nil {
		return nil, err
	}
	// Recheck the selected parent after DNS, then reserve the new name exclusively.
	base, err := parent.Stat(".")
	if err != nil || !cloneSameDir(parent.Name(), base) {
		return nil, errCloneProject
	}
	if err := parent.Mkdir(name, 0700); err != nil {
		return nil, errCloneProject
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, errCloneProject
	}
	pinned, err := dir.Stat(".")
	if err != nil || !cloneSameDir(target, pinned) {
		dir.Close()
		return nil, errCloneProject
	}
	cmd := cloneCommand(ctx, target, q.URL, resolve)
	if cloneCanPinDNS(ctx, cmd, run) && ctx.Err() == nil && cloneSameDir(target, pinned) {
		err = run(cmd)
	} else {
		err = errCloneProject
	}
	if err != nil || ctx.Err() != nil {
		// Never recursively remove a checkout or a directory supplied by another writer.
		dir.Close()
		if current, e := parent.Lstat(name); e == nil && current.IsDir() && os.SameFile(pinned, current) {
			_ = parent.Remove(name)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errCloneProject
	}
	defer dir.Close()
	git, err := dir.Lstat(".git")
	if err != nil || !git.IsDir() || !cloneSameDir(parent.Name(), base) || !cloneSameDir(target, pinned) {
		return nil, errCloneProject
	}
	w, err := h.manager.OpenWorkspace(ctx, catalog.OpenInput{Root: target, ProjectID: q.ProjectID})
	if err != nil {
		return nil, errCloneProject
	}
	h.publish(stateChange{kind: "workspace.updated", workspaceID: w.ID, projectID: w.ProjectID})
	return object{"id": w.ID, "workspaceID": w.ID, "projectID": w.ProjectID}, nil
}

func cloneSource(raw string) (domain, name string) {
	if len(raw) > 4096 || !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "%?#\\") {
		return "", ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Host == "" || u.Host != u.Hostname() && u.Host != u.Hostname()+":443" {
		return "", ""
	}
	domain = u.Hostname()
	labels := strings.Split(domain, ".")
	tld := strings.ToLower(labels[len(labels)-1])
	if len(domain) > 253 || len(labels) < 2 || len(tld) < 2 || tld[0] < 'a' || tld[0] > 'z' {
		return "", ""
	}
	switch tld {
	case "localhost", "local", "internal", "lan", "home", "arpa", "onion":
		return "", ""
	}
	for _, label := range labels {
		if !cloneLabel.MatchString(label) {
			return "", ""
		}
	}
	for segment := range strings.SplitSeq(strings.TrimSuffix(strings.TrimPrefix(u.Path, "/"), "/"), "/") {
		if !cloneSegment.MatchString(segment) || strings.Contains(segment, "..") || strings.HasSuffix(segment, ".") {
			return "", ""
		}
		name = segment
	}
	if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".git") {
		name = name[:len(name)-4]
	}
	if !filepath.IsLocal(name) || cloneDevice.MatchString(name) || strings.HasSuffix(name, ".") {
		return "", ""
	}
	return strings.ToLower(domain), name
}

// Reject mixed answers too. Pass curl one checked address, keeping the original
// hostname in the URL for TLS verification and the stored origin.
func cloneResolve(ctx context.Context, domain string, lookup cloneLookup) (string, error) {
	addresses, err := lookup(ctx, "ip", domain+".")
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil || len(addresses) == 0 {
		return "", errCloneProject
	}
	for _, ip := range addresses {
		if !clonePublicIP(ip.Unmap()) {
			return "", errCloneProject
		}
	}
	ip := addresses[0].Unmap()
	if ip.Is6() {
		return domain + ":443:[" + ip.String() + "]", nil
	}
	return domain + ":443:" + ip.String(), nil
}

// IsGlobalUnicast includes special-purpose networks, including shared address space.
var cloneGlobalV6 = netip.MustParsePrefix("2000::/3")
var cloneReserved = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func clonePublicIP(ip netip.Addr) bool {
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || ip.Is6() && !cloneGlobalV6.Contains(ip) {
		return false
	}
	return !slices.ContainsFunc(cloneReserved, func(p netip.Prefix) bool { return p.Contains(ip) })
}

func cloneContains(base, path string) bool {
	rel, err := filepath.Rel(base, path)
	return err == nil && filepath.IsLocal(rel)
}

func cloneSameDir(path string, pinned os.FileInfo) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && os.SameFile(info, pinned)
}

func cloneParent(raw, name, dataDir string) (*os.Root, error) {
	root := filepath.FromSlash(raw)
	if !filepath.IsAbs(root) || !utf8.ValidString(root) || strings.ContainsAny(root, "\x00\r\n") ||
		strings.HasPrefix(raw, "//") || strings.HasPrefix(root, `\\`) || strings.ContainsRune(root, filepath.ListSeparator) ||
		filepath.Clean(root) != root {
		return nil, errCloneProject
	}
	real, err := filepath.EvalSymlinks(root)
	if err != nil || real != root {
		return nil, errCloneProject
	}
	path := "/" + strings.ToLower(filepath.ToSlash(filepath.Join(root, name))) + "/"
	if strings.Contains(path, "/.git/") || strings.Contains(path, "/.agents/worktrees/") {
		return nil, errCloneProject
	}
	state, err := os.Stat(dataDir)
	if err != nil || !state.IsDir() {
		return nil, errCloneProject
	}
	// Compare identities as well as paths so an alias of the private directory is denied.
	for p := root; ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err != nil || !info.IsDir() || os.SameFile(info, state) {
			return nil, errCloneProject
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	return os.OpenRoot(root)
}

// Older Git silently ignores unknown -c keys. Refuse a second, unchecked DNS lookup.
func cloneCanPinDNS(ctx context.Context, cmd *exec.Cmd, run func(*exec.Cmd) error) bool {
	if cmd.Err != nil || !filepath.IsAbs(cmd.Path) {
		return false
	}
	var options strings.Builder
	probe := hostexec.CommandContext(ctx, cmd.Path, "--no-pager", "help", "--config")
	probe.Dir, probe.Env, probe.Stdout, probe.WaitDelay = cmd.Dir, cmd.Env, &options, cmd.WaitDelay
	return run(probe) == nil && slices.Contains(strings.Fields(strings.ToLower(options.String())), "http.curloptresolve")
}

func cloneCommand(ctx context.Context, target, raw, resolve string) *exec.Cmd {
	args := []string{
		"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false",
		"-c", "core.attributesFile=" + os.DevNull, "-c", "core.symlinks=false",
		"-c", "core.protectNTFS=true", "-c", "core.protectHFS=true",
		"-c", "filter.lfs.process=", "-c", "filter.lfs.smudge=", "-c", "filter.lfs.clean=", "-c", "filter.lfs.required=false",
		"-c", "credential.helper=", "-c", "credential.interactive=false", "-c", "core.askPass=",
		"-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "http.proxy=", "-c", "http.followRedirects=false", "-c", "http.sslVerify=true", "-c", "http.curloptResolve=" + resolve,
		"-c", "submodule.recurse=false", "-c", "fetch.recurseSubmodules=false",
	}
	if runtime.GOOS == "windows" {
		// The path to Git for Windows' CA bundle normally comes from its disabled system config.
		args = append(args, "-c", "http.sslBackend=schannel")
	}
	args = append(args, "clone", "--template=", "--no-local", "--no-recurse-submodules", "--", raw, ".")
	cmd := hostexec.CommandContext(ctx, "git", args...)
	cmd.Dir = target
	cmd.WaitDelay = 2 * time.Second
	// Nothing from the caller's Git config, credential store, proxies or askpass environment.
	home := filepath.Join(target, ".git", "empty-home")
	cmd.Env = []string{
		"PATH=" + filepath.Dir(cmd.Path), "SystemRoot=" + os.Getenv("SystemRoot"),
		"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home,
		"GIT_CEILING_DIRECTORIES=" + filepath.Dir(target),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_ATTR_NOSYSTEM=1",
		"GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0", "GIT_LFS_SKIP_SMUDGE=1", "GIT_NO_LAZY_FETCH=1",
	}
	return cmd
}

// Read only literal aliases. Never expand Include, Match or patterns.
func (h *host) sshHosts() (object, error) {
	if !h.sshEnabled() {
		return nil, core.ErrDenied
	}
	empty := object{"hosts": []string{}}
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || strings.HasPrefix(filepath.ToSlash(home), "//") {
		return nil, core.ErrDenied
	}
	root, err := os.OpenRoot(home)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return nil, core.ErrDenied
	}
	defer root.Close()
	folder, err := root.Lstat(".ssh")
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil || !folder.IsDir() {
		return nil, core.ErrDenied
	}
	ssh, err := root.OpenRoot(".ssh")
	if err != nil {
		return nil, core.ErrDenied
	}
	defer ssh.Close()
	pinned, err := ssh.Stat(".")
	if err != nil || !os.SameFile(folder, pinned) {
		return nil, core.ErrDenied
	}
	const limit = 1 << 20
	info, err := ssh.Lstat("config")
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, core.ErrDenied
	}
	file, err := ssh.Open("config")
	if err != nil {
		return nil, core.ErrDenied
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(opened, info) {
		return nil, core.ErrDenied
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return nil, core.ErrDenied
	}
	return object{"hosts": sshAliases(string(data))}, nil
}

func sshAliases(config string) []string {
	hosts := []string{}
	seen := make(map[string]bool)
	for line := range strings.SplitSeq(config, "\n") {
		line = strings.Trim(line, " \t\r")
		i := strings.IndexAny(line, " \t=")
		if i != len("Host") || !strings.EqualFold(line[:i], "Host") {
			continue
		}
		args := strings.TrimPrefix(strings.TrimLeft(line[i:], " \t"), "=")
		for {
			args = strings.TrimLeft(args, " \t")
			if args == "" || args[0] == '#' {
				break
			}
			var alias string
			if args[0] == '"' || args[0] == '\'' {
				var ok bool
				alias, args, ok = strings.Cut(args[1:], args[:1])
				if !ok || args != "" && args[0] != ' ' && args[0] != '\t' {
					break
				}
			} else if i := strings.IndexAny(args, " \t"); i >= 0 {
				alias, args = args[:i], args[i:]
			} else {
				alias, args = args, ""
			}
			// Do not reinterpret words inside compound or escaped patterns as aliases.
			if strings.ContainsAny(alias, `"'\`) {
				break
			}
			if !sshtarget.Alias(alias) {
				continue
			}
			key := strings.ToLower(alias)
			if !seen[key] {
				seen[key] = true
				hosts = append(hosts, alias)
			}
		}
	}
	return hosts
}
