package approval

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	previewBytes = 1 << 10
	detailBytes  = 6 << 10
)

// Static hints are positive observations only. They are derived from sanitized
// source and can never prove the absence of an effect, or select a rule.
type ScriptAnalysis struct {
	Runtime  string   `json:"runtime"`
	Coverage string   `json:"coverage"`
	Signals  []Signal `json:"signals,omitempty"`
}

type Signal struct {
	Kind  string `json:"kind"`
	Lines []int  `json:"lines"`
}

var scriptPatterns = []struct {
	kind    string
	pattern *regexp.Regexp
}{
	{"entry", regexp.MustCompile(`\b(?:require\.main\s*={2,3}\s*module|__name__\s*==|func (?:main|Test\w*)\s*\(|module\.exports\s*=)`)},
	{"delete", regexp.MustCompile(`(?i)\b(?:(?:rm|rmdir|unlink|remove|removeall|rmtree)(?:sync)?\s*\(|Remove-Item\b)`)},
	{"subprocess", regexp.MustCompile(`(?i)\b(?:child_process|subprocess|Start-Process|exec\.Command|os\.system|(?:spawn|execFile|exec)(?:sync)?\s*\()`)},
	{"dynamic_code", regexp.MustCompile(`(?i)\b(?:eval\s*\(|new\s+Function\s*\(|Invoke-Expression\b|import\s*\()`)},
	{"network_request", regexp.MustCompile(`(?i)\b(?:fetch\s*\(|(?:http[s]?|requests|axios)\.(?:get|post|request|put|send)\s*\(|Invoke-(?:WebRequest|RestMethod)|net\.Dial|\.urlopen\s*\(|page\.goto\s*\()`)},
	{"write", regexp.MustCompile(`(?i)\b(?:(?:writeFile|appendFile|createWriteStream|rename|copyFile|mkdir|write_text|write_bytes|move|replaceFile)(?:sync)?\s*\(|open\s*\([^)]*,\s*['"][wax]|Set-Content|Out-File|New-Item|Move-Item|Copy-Item)`)},
	{"database", regexp.MustCompile(`(?i)\b(?:sqlite3?|sql\.Open|psycopg\w*|mysql|postgres|mongodb|Invoke-Sqlcmd)\b`)},
	{"environment", regexp.MustCompile(`(?i)\b(?:process\.env|os\.(?:getenv|environ)|env:|Environment\]::GetEnvironmentVariable)`)},
	{"loopback_listen", regexp.MustCompile(`(?i)\blisten\s*\([^)]*['"](?:127\.0\.0\.1|localhost|::1)['"]`)},
	{"listen", regexp.MustCompile(`(?i)\b(?:listen|bind|listenAndServe)\s*\(`)},
	{"browser_launch", regexp.MustCompile(`(?i)\b(?:chromium|firefox|webkit|puppeteer)\.launch\w*\s*\(`)},
	{"browser_route", regexp.MustCompile(`(?i)\b(?:page|context)\.route\s*\(`)},
	{"read", regexp.MustCompile(`(?i)\b(?:(?:readFile|createReadStream|open|read_text|read_bytes)(?:sync)?\s*\(|Get-Content\b)`)},
	{"temporary_files", regexp.MustCompile(`(?i)\b(?:tempfile|mkdtemp\w*|tempdir|tmpdir|GetTempPath|New-TemporaryFile)\b`)},
	{"cleanup", regexp.MustCompile(`(?i)\b(?:finally\b|(?:close|closeAllConnections|dispose|cleanup)\s*\()`)},
}

func describeScript(path string, d *Detail) {
	rt := "javascript"
	switch strings.ToLower(filepath.Ext(path)) {
	case ".py":
		rt = "python"
	case ".ps1":
		rt = "powershell"
	case ".go":
		rt = "go"
	}
	a := &ScriptAnalysis{Runtime: rt, Coverage: "partial"}
	lines := strings.Split(d.Text, "\n")
	last := make([]int, len(scriptPatterns))
	first := make([]int, len(scriptPatterns))
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || line == hidden || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			continue
		}
		for j, pattern := range scriptPatterns {
			if pattern.pattern.MatchString(line) {
				if first[j] == 0 {
					first[j] = i + 1
				}
				last[j] = i + 1
			}
		}
	}
	for j, n := range first {
		if n == 0 {
			continue
		}
		signal := Signal{Kind: scriptPatterns[j].kind, Lines: []int{n}}
		if last[j] != n {
			signal.Lines = append(signal.Lines, last[j])
		}
		a.Signals = append(a.Signals, signal)
	}
	d.Analysis = a
	if len(d.Text) > previewBytes && len(a.Signals) > 0 {
		// Include late entry points in the first request, even on a large test.
		d.preview = rankedLines(lines, a.Signals, previewBytes)
	}
	if len(d.Text) > detailBytes {
		d.Text = rankedLines(lines, a.Signals, detailBytes)
		d.Truncated = true
	}
}

// Reserve space for different effects before repeated matches and adjacent
// lines. Original line numbers make discontinuities and ordering explicit.
func rankedLines(lines []string, signals []Signal, limit int) string {
	var b strings.Builder
	seen := make(map[int]bool)
	add := func(n int) {
		if n <= 0 || n > len(lines) || seen[n] || limit-b.Len() < 32 {
			return
		}
		seen[n] = true
		line := strings.TrimSpace(lines[n-1])
		if line == "" || line == hidden {
			return
		}
		text, _ := Clip(line, min(280, limit-b.Len()-12))
		fmt.Fprintf(&b, "L%d %s\n", n, text)
	}
	for _, signal := range signals {
		add(signal.Lines[0])
	}
	for _, signal := range signals {
		add(signal.Lines[len(signal.Lines)-1])
	}
	for _, signal := range signals {
		for _, n := range signal.Lines {
			add(n - 1)
			add(n + 1)
		}
	}
	for i := 1; i <= len(lines) && limit-b.Len() >= 32; i++ {
		add(i)
		add(len(lines) + 1 - i)
	}
	return b.String()
}
