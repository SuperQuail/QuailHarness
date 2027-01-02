package ssh

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/runner/local"
)

// TestLiveLoopback requires a disposable Linux serve --root checkout with a
// committed note containing "before\n". The loopback endpoint must accept only
// the bridge command for user qh. Set QH_LIVE_SSH_DIR to an absolute private
// directory with identity and known_hosts (alias qh-live), QH_LIVE_SSH_PORT to
// its port, QH_LIVE_SSH_ROOT to the checkout and QH_LIVE_SSH_BIN to OpenSSH.
// Run go test ./runner/ssh -run '^TestLiveLoopback$' -count=1 -v.
func TestLiveLoopback(t *testing.T) {
	dir := os.Getenv("QH_LIVE_SSH_DIR")
	if dir == "" {
		t.Skip("requires disposable loopback SSH fixture")
	}
	bin := os.Getenv("QH_LIVE_SSH_BIN")
	port, err := strconv.Atoi(os.Getenv("QH_LIVE_SSH_PORT"))
	if err != nil || port < 1 || port > 65535 || !filepath.IsAbs(dir) || !filepath.IsAbs(bin) || strings.ContainsAny(dir, "%\"\r\n$") {
		t.Fatal("invalid live SSH fixture")
	}
	for _, name := range []string{"identity", "known_hosts"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			t.Fatalf("missing or invalid fixture %s", name)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cfg := Config{Host: "qh-live", Root: os.Getenv("QH_LIVE_SSH_ROOT"), NodeID: "test"}
	opens := 0
	dropped := make(chan struct{})
	c, err := dial(ctx, cfg, func() (io.ReadWriteCloser, error) {
		opens++
		args := []string{
			"-F", "none", "-oHostName=127.0.0.1", "-oHostKeyAlias=qh-live",
			"-oGlobalKnownHostsFile=none", "-oStrictHostKeyChecking=yes",
			`-oUserKnownHostsFile="` + filepath.ToSlash(filepath.Join(dir, "known_hosts")) + `"`,
			"-oIdentityAgent=none", "-oIdentitiesOnly=yes", "-oPreferredAuthentications=publickey",
			"-i", filepath.Join(dir, "identity"), "-p", strconv.Itoa(port), "-l", "qh",
		}
		cmd := exec.CommandContext(ctx, bin, append(args, arguments(cfg.Host)...)...)
		diag := &diagnostic{reason: "SSH runner handshake failed"}
		cmd.Stderr = diag
		cmd.WaitDelay = 2 * time.Second
		in, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			in.Close()
			return nil, err
		}
		if err = cmd.Start(); err != nil {
			in.Close()
			out.Close()
			return nil, err
		}
		p := &process{Reader: out, Writer: in, cmd: cmd, diag: diag}
		if opens == 1 {
			p.Reader = &dropLiveReply{source: out, dropped: dropped}
		}
		return p, nil
	})
	if err != nil {
		t.Fatal("dial", err)
	}
	defer c.Close()
	ref := core.WorkspaceRef{}
	status, err := c.GitStatus(ctx, ref)
	if err != nil || !status.Clean || status.Head == "" || status.Root != cfg.Root {
		t.Fatal("expected clean disposable checkout", err)
	}
	action := func(name string, args map[string]any) core.ToolContext {
		tc := core.ToolContext{Root: cfg.Root, Mode: core.FullAccess, TaskID: "live", RunID: "live", ActionID: rand.Text(), CallID: rand.Text(), AllowBackground: true}
		tc.Call.Tool.Name = name
		tc.Call.Args, _ = json.Marshal(args)
		return tc
	}
	type result struct {
		Content, Version, Stdout, Output string
		Code                             int    `json:"exit_code"`
		ID                               string `json:"job_id"`
		Ref                              string `json:"process_ref"`
	}
	run := func(tc core.ToolContext) result {
		t.Helper()
		var r result
		b, err := c.Run(ctx, tc)
		if err != nil || json.Unmarshal(b, &r) != nil {
			t.Fatal(tc.Call.Tool.Name, err)
		}
		return r
	}
	read := func(name string) result { return run(action("read_file", map[string]any{"path": name})) }
	note := read("note")
	if note.Content != "before\n" || note.Version == "" {
		t.Fatal("unexpected fixture")
	}
	before, err := c.CaptureCheckpoint(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	run(action("write_file", map[string]any{"path": "note", "content": "after\n", "expected_version": note.Version}))
	after, err := c.CaptureCheckpoint(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := c.CheckpointChanges(ctx, before.ID, after.ID)
	if err != nil || len(changes) != 1 || changes[0].Path != "note" || changes[0].Kind != "modify" {
		t.Fatal("snapshot changes", err)
	}
	old, err := c.ReadCheckpoint(ctx, before.ID, "note")
	if err != nil || string(old) != "before\n" {
		t.Fatal("snapshot contents", err)
	}
	diff, err := c.GitDiff(ctx, ref, local.GitDiffOptions{})
	if err != nil || !strings.Contains(diff, "-before\n+after") {
		t.Fatal("git diff", err)
	}
	t.Log("versioned file write, Git status/diff and checkpoint history passed")
	command := func(script string, tty bool) core.ToolContext {
		return action("exec_command", map[string]any{"argv": []string{"/bin/sh", "-ec", script}, "tty": tty})
	}
	check := run(command(`test "$(uname -s)" = Linux && test "$(cat note)" = after && printf linux-ok`, false))
	if check.Code != 0 || check.Stdout != "linux-ok" {
		t.Fatal("Linux command")
	}
	once := command(`printf x >> count; printf live-committed`, false)
	if _, err = c.Run(ctx, once); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("lost response", err)
	}
	select {
	case <-dropped:
	default:
		t.Fatal("transport failed before expected response")
	}
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal("reconnect", err)
	}
	receipt, err := c.Reconcile(ctx, once.ActionID)
	if err != nil || receipt.State != "Succeeded" || receipt.CallID != once.CallID {
		t.Fatal("receipt", err)
	}
	if got := run(once); got.Stdout != "live-committed" || got.Code != 0 || read("count").Content != "x" || opens != 2 {
		t.Fatal("lost or duplicated execution")
	}
	t.Log("Linux command, lost response, explicit reconnect and single execution passed")
	job := run(command(`test -t 0; read -r line; printf 'received-%s' "$line"`, true))
	if job.ID == "" || job.Ref == "" {
		t.Fatal("missing tty job")
	}
	c.link.close()
	if err = c.Reconnect(ctx); err != nil {
		t.Fatal("tty reconnect", err)
	}
	run(action("job_input", map[string]any{"job_id": job.ID, "process_ref": job.Ref, "chars": "hello\r"}))
	data, err := c.WaitJob(ctx, job.ID, job.Ref)
	var done result
	if err != nil || json.Unmarshal(data, &done) != nil || done.Code != 0 || !strings.Contains(done.Output, "received-hello") {
		t.Fatal("tty after reconnect", err)
	}
	t.Log("PTY input/output survived transport loss")
}

// Lose the reply only after observing the actual successful remote side effect.
// Returning EOF makes link close the OpenSSH process before delivering the frame.
type dropLiveReply struct {
	source  io.Reader
	pending bytes.Reader
	dropped chan struct{}
}

func (d *dropLiveReply) Read(p []byte) (int, error) {
	if d.pending.Len() == 0 {
		var r response
		if err := readFrame(d.source, &r); err != nil {
			return 0, err
		}
		if r.Error == "" && bytes.Contains(r.Data, []byte("live-committed")) {
			close(d.dropped)
			return 0, io.EOF
		}
		b, err := frame(r)
		if err != nil {
			return 0, err
		}
		d.pending.Reset(b)
	}
	return d.pending.Read(p)
}
