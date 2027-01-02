package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/superquail/quailharness/core"
)

func TestIncrementalStreams(t *testing.T) {
	var o output
	stdout, stderr := stream{&o, false}, stream{&o, true}
	first := strings.Repeat("a", pageSize-1)
	stdout.Write([]byte(first))
	stderr.Write([]byte("测试"))
	stdout.Write([]byte("finish"))
	page := map[string]any{}
	o.read(page, 0, false, false)
	if page["output"] != first || page["stdout"] != first || page["stderr"] != "" || page["cursor"] != int64(len(first)) {
		t.Fatal("split Unicode character")
	}
	o.read(page, page["cursor"].(int64), false, false)
	if page["output"] != "测试finish" || page["stdout"] != "finish" || page["stderr"] != "测试" {
		t.Fatal(page)
	}
	stderr.Write(bytes.Repeat([]byte("b"), outputLimit))
	o.read(page, prefixLimit, false, false)
	if page["skipped_bytes"] == nil || page["stderr"] != strings.Repeat("b", pageSize) || page["cursor"] != o.total {
		t.Fatal("incorrect gap or tail")
	}
}

func TestPartialArchive(t *testing.T) {
	r, tc := fixture(t)
	calls := 0
	tc.PublishOutput = func(string, []byte) (string, error) {
		calls++
		if calls == 1 {
			return "partial", nil
		}
		return "", core.ErrLimit
	}
	data, err := r.Run(t.Context(), child(t, tc, "big", nil))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil || fields["output_error"] == nil || fields["output_ref"] != nil || fields["truncated"] != true || calls != 2 {
		t.Fatal("incomplete archive reported as complete")
	}
}

func TestCancellation(t *testing.T) {
	r, tc := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timer := time.AfterFunc(250*time.Millisecond, cancel)
	defer timer.Stop()
	data, err := core.RunBuiltin(ctx, r, child(t, tc, "sleep", nil), false)
	v := parse(t, data, err)
	if v.State != "Stopped" || v.TimedOut {
		t.Fatal(v)
	}
}

func TestReceiptEviction(t *testing.T) {
	r, tc := fixture(t)
	tc = tool(tc, "job_list", map[string]any{})
	tc.CallID = "call"
	for i := 0; i < 514; i++ {
		tc.ActionID = fmt.Sprint(i)
		if _, err := r.Run(t.Context(), tc); !errors.Is(err, core.ErrUnsupported) {
			t.Fatal(err)
		}
	}
	tc.ActionID = "0"
	if _, err := r.Run(t.Context(), tc); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal("expired call was reissued", err)
	}
	if _, err := r.Reconcile(t.Context(), "0"); !errors.Is(err, core.ErrOutcomeUnknown) {
		t.Fatal(err)
	}
}
