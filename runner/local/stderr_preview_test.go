package local

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStderrPreviewSurvivesNoisyStdout(t *testing.T) {
	var log output
	stdout, stderr := stream{log: &log}, stream{log: &log, err: true}
	padding := bytes.Repeat([]byte("x"), pageSize)
	const marker = "compile error: 缺少参数\n"
	stdout.Write(padding)
	stderr.Write([]byte(marker))
	stdout.Write(padding)
	v := map[string]any{}
	log.read(v, 0, true, false)
	if v["stderr"] != marker || v["truncated"] != true || v["stderr_truncated"] != nil ||
		strings.Contains(v["output"].(string), marker) {
		t.Fatalf("error missing from preview: %q", v["stderr"])
	}
	// The independent excerpt must not change the merged job cursor.
	for i := 0; i < 3; i++ {
		p := map[string]any{}
		log.read(p, int64(i*pageSize), false, false)
		want := ""
		if i == 1 {
			want = marker
		}
		if p["stderr"] != want {
			t.Fatalf("page %d: %q", i, p["stderr"])
		}
	}
	tty := map[string]any{}
	log.read(tty, 0, true, true)
	if tty["stderr"] != nil {
		t.Fatal("TTY cannot identify stderr")
	}
}

func TestStderrPreviewRuneAtRingBoundary(t *testing.T) {
	for _, offset := range []int{0, 1, 2, 3} {
		var log output
		head := strings.Repeat("a", stderrEdge-offset)
		tail := strings.Repeat("x", stderrEdge)
		log.retainStderr([]byte(head + "🦆" + tail))
		p, clipped := log.previewStderr()
		if !clipped || !utf8.Valid(p) || string(p) != head+"\n...\n"+tail {
			t.Fatalf("bad UTF-8 boundary at offset %d", offset)
		}
	}
}

func TestStderrPreviewBoundedAcrossWrites(t *testing.T) {
	var log output
	stderr := stream{log: &log, err: true}
	data := []byte("first\n" + strings.Repeat("中文🦆", 20000) + "\nfinal")
	for len(data) > 0 {
		k := min(317, len(data))
		stderr.Write(data[:k])
		data = data[k:]
	}
	v := map[string]any{}
	log.read(v, 0, true, false)
	note := v["stderr"].(string)
	if !utf8.ValidString(note) || !strings.HasPrefix(note, "first\n") || !strings.HasSuffix(note, "\nfinal") ||
		!strings.Contains(note, "\n...\n") || v["stderr_truncated"] != true || len(log.errPreview) > 2*stderrEdge || len(note) > 2*stderrEdge+5 {
		t.Fatal("invalid stderr excerpt", len(note), v["stderr_truncated"])
	}
}
