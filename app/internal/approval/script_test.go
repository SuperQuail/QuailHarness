package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestRedactionBoundaries(t *testing.T) {
	for _, value := range []string{
		"const apiKey='PRIVATE_PAYLOAD'",
		"const API_KEY =\n  'PRIVATE_PAYLOAD'",
		"const token = 'PRIVATE_PAYLOAD' +\n  'SECOND_FRAGMENT'",
		"const secret = `PRIVATE_PAYLOAD\nSECOND_FRAGMENT`;",
		"const credentials = {\n  value:'PRIVATE_PAYLOAD'\n}",
		"const secretKey = // continued\n 'PRIVATE_PAYLOAD'",
		"const apiKey = `PRIVATE_PAYLOAD\nSECOND_FRAGMENT`",
		"$token = \"PRIVATE_PAYLOAD\nSECOND_FRAGMENT\"",
		"const msg = `PRIVATE_PAYLOAD\nsecret: SECOND_FRAGMENT\nend`;",
		"assert.doesNotMatch(x, /secret\\/PRIVATE_PAYLOAD/)",
		"secret = \"\"\"PRIVATE_PAYLOAD\nSECOND_FRAGMENT\"\"\"",
		"$token = @\"\nPRIVATE_PAYLOAD\nSECOND_FRAGMENT\n\"@",
		"-----BEGIN PRIVATE KEY-----\nPRIVATE_PAYLOAD\n-----END PRIVATE KEY-----",
		"const url='https://user:PRIVATE_PAYLOAD@example.test'",
		"headers['Authorization'] = 'Bearer PRIVATE_PAYLOAD'",
	} {
		got, redacted := redact("setup()\n" + value + "\nserver.close()")
		if !redacted || strings.Contains(got, "PRIVATE_PAYLOAD") || strings.Contains(got, "SECOND_FRAGMENT") || !strings.Contains(got, "setup()") || !strings.Contains(got, "server.close()") || strings.Count(got, "\n") != 2+strings.Count(value, "\n") {
			t.Errorf("wrong retained scope: %q", got)
		}
	}
	for _, v := range []string{"-----BEGIN PRIVATE KEY-----\nPRIVATE_PAYLOAD", "token = `first\nPRIVATE_PAYLOAD", "secret = [\nPRIVATE_PAYLOAD"} {
		if text, masked := redact(v); !masked || strings.Contains(text, "PRIVATE_PAYLOAD") {
			t.Fatalf("unclosed literal leaked: %s", text)
		}
	}
}

func TestReviewUsesLateScriptSignalsWithoutSensitiveMaterial(t *testing.T) {
	content := "const apiKey = `PRIVATE_PAYLOAD\nSECOND_FRAGMENT`;\n" +
		strings.Repeat("assert.equal(value, expected)\n", 950) +
		"const bytes = readFileSync('dist/index.html')\nserver.listen(0,'127.0.0.1')\n" +
		"await page.route('**/*', route=>route.abort())\nconst browser=await chromium.launch()\n" +
		"if(require.main===module) run()\nfinally { await browser.close() }"
	op := Classify("exec_command", raw(command{Argv: []string{"node", "tests/local.cjs"}}))
	get := func(text string) Sources {
		return Collect(t.Context(), op, func(context.Context, string) (Page, error) { return Page{Version: "v", Content: text}, nil })
	}
	sources := get(content)
	if !sources.Incomplete || !sources.Items[0].Redacted || !sources.Items[0].Truncated || len(sources.Items[0].Text) > detailBytes {
		t.Fatal("incomplete coverage not marked")
	}
	p := testPrompt(t)
	if !p.Enrich(sources, nil) {
		t.Fatal("summary did not fit")
	}
	for i := range 2 {
		var ev Evidence
		if json.Unmarshal(p.Evidence, &ev) != nil || len(ev.Related) != 1 {
			t.Fatal("missing entry")
		}
		for _, want := range []string{"loopback_listen", "browser_launch", "browser_route", "entry", "cleanup", "read", "chromium.launch", "L956"} {
			if !strings.Contains(string(p.Evidence), want) {
				t.Errorf("missing %s", want)
			}
		}
		if len(p.Evidence) > EvidenceBytes || strings.Contains(string(p.Evidence), "PRIVATE_PAYLOAD") || strings.Contains(string(p.Evidence), "SECOND_FRAGMENT") {
			t.Fatal("unsafe evidence")
		}
		if i == 0 && !p.expand("E1") {
			t.Fatal("expansion unavailable")
		}
	}
	if get(content+"\nspawn('tool')").Digest == sources.Digest {
		t.Fatal("observed behavior is not bound")
	}
}
func TestScriptSignalsCoverDifferentRuntimes(t *testing.T) {
	for _, tc := range []struct {
		path, text string
		want       []string
	}{
		{"test.py", "import subprocess\nimport sqlite3\nos.getenv('x')\nrequests.get(url)\nos.unlink('file')\neval(x)", []string{"subprocess", "database", "environment", "network_request", "delete", "dynamic_code"}},
		{"check.ps1", "Start-Process notepad\nSet-Content -Path out.txt\nRemove-Item out.txt\nInvoke-RestMethod $url", []string{"subprocess", "write", "delete", "network_request"}},
		{"file_test.go", "func TestApp(t *testing.T){\n t.TempDir()\n os.WriteFile(path,data,0644)\n}", []string{"entry", "temporary_files", "write"}},
	} {
		d := Detail{Text: tc.text}
		describeScript(tc.path, &d)
		for _, want := range tc.want {
			if !strings.Contains(fmt.Sprint(d.Analysis.Signals), want) {
				t.Errorf("%s lacks %s: %+v", tc.path, want, d.Analysis)
			}
		}
	}
}
