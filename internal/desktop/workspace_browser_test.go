//go:build workspace_browser

package desktop_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/app"
	"github.com/superquail/quailharness/app/toolset"
	"github.com/superquail/quailharness/core"
	"github.com/superquail/quailharness/internal/desktop"
	"github.com/superquail/quailharness/runner/local"
)

// After npm run build, with Chrome installed:
// go test -tags workspace_browser -count=1 -run '^TestWorkspaceBrowser$' ./internal/desktop
func TestWorkspaceBrowser(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil || !filepath.IsAbs(node) {
		t.Fatal("need an absolute Node executable on PATH")
	}
	node, err = filepath.EvalSymlinks(node)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ mode, choice, receipt, tool string }{
		{"explicit", "deny", "Denied", "Denied"},
		{"explicit", "allow_once", "Approved", "Succeeded"},
		{"auto", "deny", "Denied", "Denied"},
		{"auto", "allow_once", "Approved", "Succeeded"},
		{"review", "deny", "Denied", "Denied"},
		{"review", "allow_once", "Approved", "Succeeded"},
	} {
		t.Run(tc.mode+"/"+tc.choice, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			base, err := filepath.Abs(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(base, "workspace")
			target := filepath.Join(base, "outside.txt")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			// Append so a second dispatch is observable even with identical argv.
			params := map[string]any{
				"argv": []string{node, "-e", `require('node:fs').appendFileSync(process.argv[1], 'once')`, target},
			}
			if tc.mode == "explicit" {
				params["sandbox_permissions"] = "require_escalated"
				params["justification"] = "Append one marker to the test file beside the temporary workspace."
			}
			args, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			model := core.ModelFunc(func(_ context.Context, req core.Request) (core.Reply, error) {
				last := req.Messages[len(req.Messages)-1]
				switch last.Role {
				case "user":
					return core.Reply{Calls: []core.ProposedCall{{CallID: "marker", Tool: core.ToolRef{Name: "exec_command"}, Args: args}}}, nil
				case "tool":
					if len(last.Parts) == 1 && last.Parts[0].Failed == (tc.choice == "deny") {
						return core.Reply{Text: "done"}, nil
					}
				}
				return core.Reply{}, errors.New("unexpected model input")
			})
			runner, err := local.New(local.Config{Root: root})
			if err != nil {
				t.Fatal(err)
			}
			defer runner.Close()
			mode := core.WorkspaceWrite
			if tc.mode == "review" {
				mode = core.AutoApprove
			}
			reviewer := core.ModelFunc(func(context.Context, core.Request) (core.Reply, error) {
				return core.Reply{Text: `{"decision":"ask","risk":"medium","reason":"confirm the external marker"}`}, nil
			})
			e, err := app.New(model, app.WithWorkspace(root, mode), app.WithRunner(runner), app.WithToolset(toolset.Of(toolset.Commands)), app.WithModels(app.ModelMap{"review": reviewer}))
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			if mode == core.AutoApprove {
				if _, err := e.Models().Bind(ctx, app.Binding{Purpose: app.PurposeApproval, ModelID: "review"}); err != nil {
					t.Fatal(err)
				}
			}
			s, err := e.Session(ctx, "workspace-browser")
			if err != nil {
				t.Fatal(err)
			}
			run, err := s.Chat(ctx, "Append the test marker once.")
			if err != nil || run.WaitReason != "approval" || run.ApprovalID == "" {
				t.Fatalf("expected pending approval, state=%s err=%v", run.State, err)
			}
			a, err := e.Approvals().Get(ctx, run.ApprovalID)
			if err != nil || a.ID != run.ApprovalID || a.WorkspaceEscalation != (mode == core.WorkspaceWrite) || (a.ReviewID != "") != (mode == core.AutoApprove) || a.Purpose != "exec_command" || a.Root != root || a.Command != string(args) {
				t.Fatal("refusing unexpected workspace request")
			}
			check := func(state string) {
				t.Helper()
				call, err := e.Tools().Result(ctx, a.CallID)
				if err != nil || call.State != state {
					t.Fatalf("want tool %s, got %s (%v)", state, call.State, err)
				}
				if state != "Succeeded" {
					if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("unexpected external file before approval or after denial")
					}
					return
				}
				var result struct {
					Exit *int `json:"exit_code"`
				}
				if json.Unmarshal(call.Data, &result) != nil || result.Exit == nil || *result.Exit != 0 {
					t.Fatal("marker process did not exit successfully")
				}
				if data, err := os.ReadFile(target); err != nil || string(data) != "once" {
					t.Fatal("expected exactly one external marker")
				}
			}
			check("Pending")
			// Keep the server alive through the UI acknowledgement. Never forward
			// browser diagnostics, which can include navigation URLs or headers.
			var browserErr error
			open := func(url string) error {
				cmd := exec.CommandContext(ctx, node, "-e", workspaceBrowser, base, tc.mode, tc.choice, a.ID)
				cmd.Stdin = strings.NewReader(url)
				browserErr = cmd.Run()
				return browserErr
			}
			receipt, err := desktop.ReviewWorkspaceCommand(ctx, e, a.ID, os.DirFS("../../dist"), open)
			if browserErr != nil {
				var exit *exec.ExitError
				if !errors.As(browserErr, &exit) {
					t.Fatal("browser subprocess unavailable")
				}
				stage := map[int]string{
					10: "fixture", 11: "loopback", 12: "launch", 13: "navigation", 14: "dialog", 15: "loading",
					16: "invalid request", 17: "expired", 18: "GET failed", 19: "warning", 20: "fragment removal",
					21: "workspace", 22: "visible argv", 23: "full arguments", 24: "justification", 25: "button",
					26: "premature write", 27: "click", 28: "POST payload", 29: "POST response", 30: "confirmation",
				}
				t.Fatalf("browser E%d %s", exit.ExitCode(), stage[exit.ExitCode()])
			}
			if err != nil || receipt.ID != a.ID || receipt.CallID != a.CallID || receipt.State != tc.receipt {
				t.Fatalf("expected %s receipt, got %s", tc.receipt, receipt.State)
			}
			done, err := e.Runs().Wait(ctx, run.RunID)
			if err != nil || done.State != "Succeeded" || done.Text != "done" || done.ApprovalID != "" || done.WaitReason != "" {
				t.Fatalf("run did not resume: %s (%v)", done.State, err)
			}
			check(tc.tool)
		})
	}
}

const workspaceBrowser = `
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { chromium } = require('playwright-core')
let stage = 10
async function review() {
  const [base, mode, choice, id] = process.argv.slice(1)
  assert(['explicit', 'auto', 'review'].includes(mode))
  assert(['deny', 'allow_once'].includes(choice) && id && path.isAbsolute(base))
  const temp = path.resolve(process.env.GOTMPDIR || require('node:os').tmpdir())
  assert.equal(path.dirname(path.dirname(base)), temp)
  assert.match(path.basename(path.dirname(base)), new RegExp('^TestWorkspaceBrowser' + mode + choice + '[0-9]+$'))
  assert.match(path.basename(base), /^\d{3}$/)
  const root = path.join(base, 'workspace')
  assert(fs.lstatSync(root).isDirectory())
  const target = path.join(base, 'outside.txt')
  const argv = [process.execPath, '-e', "require('node:fs').appendFileSync(process.argv[1], 'once')", target]
  const expected = {argv}
  if (mode === 'explicit') {
    expected.sandbox_permissions = 'require_escalated'
    expected.justification = 'Append one marker to the test file beside the temporary workspace.'
  }
  stage = 11
  const url = fs.readFileSync(0, 'utf8')
  const { origin } = new URL(url)
  assert(/^http:\/\/127\.0\.0\.1:[1-9]\d{0,4}\/index\.html#qh-approval=[A-Za-z0-9._~-]+$/.test(url))
  stage = 12
  const browser = await chromium.launch({channel:'chrome', headless:true, args:['--no-proxy-server','--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1']})
  try {
    stage = 13
    const page = await browser.newPage({serviceWorkers:'block'})
    page.setDefaultTimeout(10000)
    let ready = false
    await page.context().route('**/*', route => {
      const req = route.request()
      const u = new URL(req.url())
      if (u.href !== origin + u.pathname) return route.abort()
      if (req.method() === 'GET' && ['/index.html','/app.js','/app.css','/_quail/approval'].includes(u.pathname)) return route.continue()
      if (ready && req.method() === 'POST' && u.pathname === '/_quail/approval') {
        ready = false
        stage = 28
        try { assert.deepEqual(req.postDataJSON(), {id, version:1, choice}) }
        catch { return route.abort() }
        stage = 29
        return route.continue()
      }
      return route.abort()
    })
    await page.goto(url)
    stage = 14
    const dialog = page.getByRole('dialog')
    await dialog.waitFor()
    stage = 15
    const warning = dialog.locator('#approval-risk')
    const failure = dialog.getByRole('status').filter({hasText:/审批请求无效|已过期|无法加载/})
    await warning.or(failure).first().waitFor()
    if (await failure.isVisible()) {
      const text = await failure.innerText()
      stage = text.includes('无效') ? 16 : text.includes('已过期') ? 17 : 18
      throw new Error()
    }
    stage = 19
    if (mode === 'review') {
      assert.match(await warning.innerText(), /工作区外/)
      assert.match(await dialog.innerText(), /confirm the external marker/)
      assert.match(await dialog.innerText(), /exec_command/)
    } else {
      assert.match(await warning.innerText(), /沙箱外运行.*工作区外.*仅限这一次/)
    }
    stage = 20
    assert.equal(page.url(), origin + '/index.html')
    stage = 21
    const workspace = dialog.locator('dt').filter({hasText:/^工作区$/}).locator('xpath=following-sibling::dd[1]')
    await workspace.waitFor()
    assert.equal(await workspace.innerText(), root)
    stage = 22
    if (mode === 'review') {
      const displayed = dialog.locator('pre')
      assert(await displayed.isVisible())
      assert.deepEqual(JSON.parse(await displayed.textContent()), expected)
    } else {
      const code = dialog.locator('code')
      assert.deepEqual(await code.allInnerTexts(), argv.map(arg => JSON.stringify(arg)))
      for (const item of await code.all()) assert(await item.isVisible())
      stage = 23
      assert.deepEqual(JSON.parse(await dialog.locator('details pre').textContent()), expected)
      stage = 24
      await dialog.getByText(expected.justification || '检测到命令可能访问工作区外的路径', {exact:true}).waitFor()
    }
    stage = 25
    const allow = choice === 'allow_once'
    const button = dialog.getByRole('button', {name:allow ? '仅允许这一次' : '拒绝', exact:true})
    assert(await button.isEnabled())
    stage = 26
    assert.equal(fs.lstatSync(target, {throwIfNoEntry:false}), undefined)
    stage = 27
    ready = true
    const [response] = await Promise.all([
      page.waitForResponse(r => r.request().method() === 'POST' && r.url() === origin + '/_quail/approval'),
      button.click()
    ])
    assert.equal(response.status(), 200)
    stage = 30
    await dialog.getByText(allow ? '已批准本次请求，仅此一次。' : '已拒绝本次请求。', {exact:true}).waitFor()
    assert(!ready)
  } finally {
    await browser.close()
  }
}
review().catch(() => { process.exitCode = stage })
`
