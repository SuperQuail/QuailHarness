package local

import (
	"fmt"
	"sync"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// The cursor addresses the merged byte stream. The live window is independent
// of archival storage. If a reader falls behind, report the gap explicitly.
const (
	pageSize    = 64 << 10
	stderrEdge  = 8 << 10
	outputLimit = 8 << 20
	prefixLimit = outputLimit - pageSize
	chunkSize   = core.MaxToolBytes - 1
	maxChunks   = 256
)

type output struct {
	mu           sync.Mutex
	prefix, tail []byte
	// One bit per retained byte identifies stderr for incremental reads.
	stderr []byte
	// A short error may be buried between megabytes of stdout, outside
	// both ends of the merged preview. Keep its own bounded head and tail.
	errPreview []byte
	errBytes   int64
	total      int64
	changed    chan struct{}
	archive    archive
}

type archive struct {
	mu      sync.Mutex
	save    func(string, []byte) (string, error)
	id      string
	pending []byte
	refs    []string
	failure string
}

// Apply backpressure to the pipe reader, never holding the job or output
// lock during host I/O. Each chunk is handed off exactly once.
func (a *archive) append(p []byte) {
	for a.save != nil && len(p) > 0 {
		n := min(len(p), chunkSize-len(a.pending))
		a.pending = append(a.pending, p[:n]...)
		p = p[n:]
		if len(a.pending) == chunkSize {
			a.flush()
		}
	}
}
func (a *archive) flush() {
	if len(a.refs) >= maxChunks {
		a.failure = "archive limit exceeded"
		a.save = nil
		a.pending = nil
		return
	}
	ref, err := a.save(fmt.Sprintf("command-%s-%03d.log", a.id, len(a.refs)+1), a.pending)
	a.pending = nil
	if err != nil || ref == "" || len(ref) > 1024 || !utf8.ValidString(ref) {
		a.failure = "could not publish all output"
		a.save = nil
		return
	}
	a.refs = append(a.refs, ref)
}
func (a *archive) finish() ([]string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.save != nil && len(a.pending) > 0 && (len(a.refs) > 0 || len(a.pending) > pageSize || !utf8.Valid(a.pending)) {
		a.flush()
	}
	a.pending = nil
	a.save = nil
	return a.refs, a.failure
}

type stream struct {
	log *output
	err bool
}

func (s stream) Write(p []byte) (int, error) {
	o := s.log
	o.archive.mu.Lock()
	defer o.archive.mu.Unlock()
	o.mu.Lock()
	start := o.total
	o.total += int64(len(p))
	k := min(len(p), prefixLimit-len(o.prefix))
	o.prefix = append(o.prefix, p[:k]...)
	if s.err {
		o.retainStderr(p)
		for i := int(start); i < len(o.prefix); i++ {
			o.mark(i, true)
		}
	}
	// The last page is a circular buffer. Even tiny writes cost O(len(p)).
	if k < len(p) {
		if o.tail == nil {
			o.tail = make([]byte, pageSize)
		}
		for i := max(k, len(p)-pageSize); i < len(p); i++ {
			idx := int((start + int64(i)) % pageSize)
			o.tail[idx] = p[i]
			o.mark(prefixLimit+idx, s.err)
		}
	}
	if o.changed != nil {
		close(o.changed)
		o.changed = nil
	}
	o.mu.Unlock()
	o.archive.append(p)
	return len(p), nil
}

func (o *output) retainStderr(p []byte) {
	n := min(len(p), 2*stderrEdge-len(o.errPreview))
	o.errPreview = append(o.errPreview, p[:n]...)
	o.errBytes += int64(n)
	for p = p[n:]; len(p) > 0; {
		i := stderrEdge + int(o.errBytes%stderrEdge)
		n = copy(o.errPreview[i:], p)
		o.errBytes += int64(n)
		p = p[n:]
	}
}

func (o *output) previewStderr() ([]byte, bool) {
	if o.errBytes <= 2*stderrEdge {
		return o.errPreview, false
	}
	i := stderrEdge + int(o.errBytes%stderrEdge)
	head := o.errPreview[:stderrEdge]
	tail := append(append(make([]byte, 0, stderrEdge), o.errPreview[i:]...), o.errPreview[stderrEdge:i]...)
	// Bytes after the head have already been overwritten by the tail ring.
	// Check only the final rune within the immutable prefix.
	start := len(head) - 1
	for start > 0 && !utf8.RuneStart(head[start]) {
		start--
	}
	if !utf8.FullRune(head[start:]) {
		head = head[:start]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	b := append(append(make([]byte, 0, 2*stderrEdge+5), head...), "\n...\n"...)
	return append(b, tail...), true
}

func (o *output) mark(i int, err bool) {
	if err {
		if i/8 >= len(o.stderr) {
			o.stderr = append(o.stderr, make([]byte, i/8+1-len(o.stderr))...)
		}
		o.stderr[i/8] |= 1 << (i % 8)
	} else if i/8 < len(o.stderr) {
		o.stderr[i/8] &^= 1 << (i % 8)
	}
}
func (o *output) watch(cursor int64) (<-chan struct{}, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if cursor < 0 || cursor > o.total {
		return nil, core.ErrInvalid
	}
	if cursor < o.total {
		return nil, nil
	}
	if o.changed == nil {
		o.changed = make(chan struct{})
	}
	return o.changed, nil
}

func (o *output) read(out map[string]any, cursor int64, preview, tty bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	base := max(int64(len(o.prefix)), o.total-pageSize)
	var b, stdout, stderr []byte
	take := func(n int64) {
		stop := min(o.total, cursor+n)
		for ; cursor < stop; cursor++ {
			i := int(cursor)
			var c byte
			if cursor < int64(len(o.prefix)) {
				c = o.prefix[i]
			} else {
				idx := int(cursor % pageSize)
				c = o.tail[idx]
				i = prefixLimit + idx
			}
			b = append(b, c)
			if !tty {
				if i/8 < len(o.stderr) && o.stderr[i/8]&(1<<(i%8)) != 0 {
					stderr = append(stderr, c)
				} else {
					stdout = append(stdout, c)
				}
			}
		}
	}
	if preview && o.total > pageSize {
		take(pageSize / 2)
		b = append(b, "\n...\n"...)
		cursor = o.total - pageSize/2
		take(pageSize / 2)
		out["truncated"] = true
	} else {
		if cursor < int64(len(o.prefix)) {
			take(min(int64(pageSize), int64(len(o.prefix))-cursor))
		}
		if cursor >= int64(len(o.prefix)) && cursor < base && len(b) == 0 {
			out["skipped_bytes"] = base - cursor
			cursor = base
		}
		if cursor >= base {
			take(int64(pageSize - len(b)))
		}
		if cursor < o.total && len(b) > 0 {
			i := len(b) - 1
			for i > 0 && !utf8.RuneStart(b[i]) && len(b)-i < 4 {
				i--
			}
			if i > 0 && !utf8.FullRune(b[i:]) {
				n := len(b) - i
				cursor -= int64(n)
				b = b[:i]
				if !tty {
					for k := range n {
						if o.isStderr(cursor + int64(k)) {
							stderr = stderr[:len(stderr)-1]
						} else {
							stdout = stdout[:len(stdout)-1]
						}
					}
				}
			}
		}
	}
	if o.total > outputLimit {
		out["dropped_bytes"] = o.total - outputLimit
		out["truncated"] = true
		out["output_limit_bytes"] = outputLimit
	}
	if !utf8.Valid(b) {
		out["invalid_utf8"] = true
	}
	if !tty {
		if preview && o.total > pageSize {
			var truncated bool
			stderr, truncated = o.previewStderr()
			if truncated {
				out["stderr_truncated"] = true
			}
		}
		out["stdout"] = string(stdout)
		out["stderr"] = string(stderr)
	}
	out["output"] = string(b)
	out["cursor"] = cursor
	out["has_more"] = cursor < o.total
}
func (o *output) isStderr(cursor int64) bool {
	i := int(cursor)
	if cursor >= prefixLimit {
		i = prefixLimit + int(cursor%pageSize)
	}
	return i/8 < len(o.stderr) && o.stderr[i/8]&(1<<(i%8)) != 0
}
