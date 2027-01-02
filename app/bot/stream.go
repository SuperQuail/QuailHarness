package bot

import (
	"context"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/superquail/quailharness/core"
)

// A struct decoder silently accepts duplicate and case-insensitive fields.
// Never let a second action or a different job overwrite an earlier one.
func decodeDecision(reply core.Reply) (decision, bool) {
	var d decision
	if len(reply.Calls) != 0 || reply.StopReason != "" && reply.StopReason != "stop" || !validUnicode(reply.Text) {
		return d, false
	}
	dec := json.NewDecoder(strings.NewReader(core.UnwrapJSONBlock(reply.Text)))
	take := func(want any) bool { v, err := dec.Token(); return err == nil && v == want }
	readString := func(dst *string) bool {
		v, err := dec.Token()
		s, ok := v.(string)
		if err != nil || !ok || *dst != "" || strings.TrimSpace(s) == "" {
			return false
		}
		*dst = s
		return true
	}
	if !take(json.Delim('{')) {
		return d, false
	}
	for dec.More() {
		key, _ := dec.Token()
		switch key {
		case "action":
			if !readString(&d.Action) {
				return d, false
			}
		case "answer":
			if !readString(&d.Answer) {
				return d, false
			}
		case "jobs":
			if d.Jobs != nil || !take(json.Delim('[')) {
				return d, false
			}
			for dec.More() {
				if len(d.Jobs) >= 32 || !take(json.Delim('{')) {
					return d, false
				}
				var j job
				for range 2 {
					field, _ := dec.Token()
					if !(field == "workspace_id" && readString(&j.WorkspaceID) || field == "text" && readString(&j.Text)) {
						return d, false
					}
				}
				if !take(json.Delim('}')) {
					return d, false
				}
				d.Jobs = append(d.Jobs, j)
			}
			if len(d.Jobs) == 0 || !take(json.Delim(']')) {
				return d, false
			}
		default:
			return d, false
		}
	}
	if !take(json.Delim('}')) {
		return d, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return d, false
	}
	switch d.Action {
	case "chat":
		return d, d.Answer != "" && d.Jobs == nil
	case "dispatch":
		return d, d.Answer == "" && d.Jobs != nil
	case "choose", "status":
		return d, d.Answer == "" && d.Jobs == nil
	}
	return d, false
}

func streamDecision(ctx context.Context, model core.LanguageModel, req core.Request, emit func(string) error, thinking func(string, string) error, chatOnly bool) (core.Reply, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var p chatPreview
	var failed error
	var summary strings.Builder
	var sent int
	var kind string
	publish := func() error {
		if thinking == nil || summary.Len() == sent || !chatOnly && p.offset == 0 {
			return nil
		}
		sent = summary.Len()
		return thinking(summary.String(), kind)
	}
	reply, err := core.Stream(ctx, model, req, func(delta core.Delta) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if delta.Text == "" || delta.CallID != "" {
			return nil
		}
		switch delta.Kind {
		case "reasoning_summary":
			if thinking == nil {
				return nil
			}
			kind = delta.ReasoningKind
			summary.WriteString(delta.Text)
			failed = publish()
		case "text":
			failed = p.append(delta.Text, func(text string) error {
				if err := publish(); err != nil {
					return err
				}
				return emit(text)
			})
			if failed == nil {
				failed = publish()
			}
		}
		if failed != nil {
			cancel()
		}
		return failed
	})
	// Even a client that ignores the consumer error cannot commit the turn.
	if failed != nil {
		return core.Reply{}, failed
	}
	if err != nil {
		return core.Reply{}, err
	}
	// A gateway may supply the last bytes only in the terminal reply. Never
	// execute a different decision from the one that produced the previews.
	if !strings.HasPrefix(reply.Text, p.packet.String()) {
		return core.Reply{}, core.ErrInvalid
	}
	if reply.ReasoningSummary == "" && thinking != nil {
		reply.ReasoningSummary, reply.ReasoningKind = summary.String(), kind
	}
	return reply, ctx.Err()
}

// Preview only an unambiguous top-level {"action":"chat","answer":"..."}
// prefix. Other member orders remain eligible for final validation only.
type chatPreview struct {
	packet, answer strings.Builder
	offset         int
	closed         bool
}

func answerStart(s string) int {
	dec := json.NewDecoder(strings.NewReader(s))
	for _, want := range []any{json.Delim('{'), "action", "chat", "answer"} {
		if v, err := dec.Token(); err != nil || v != want {
			return 0
		}
	}
	tail := s[dec.InputOffset():]
	for _, c := range []byte{':', '"'} {
		tail = strings.TrimLeft(tail, " \t\r\n")
		if len(tail) == 0 || tail[0] != c {
			return 0
		}
		tail = tail[1:]
	}
	return len(s) - len(tail)
}

// encoding/json replaces unpaired surrogates with U+FFFD. Keep incomplete
// escapes for the next delta and reject malformed pairs even on final-only input.
func escapeSize(s string) (int, error) {
	if len(s) < 2 {
		return 0, nil
	}
	if s[1] != 'u' {
		return 2, nil
	}
	if len(s) < 6 {
		return 0, nil
	}
	hi, err := strconv.ParseUint(s[2:6], 16, 16)
	if err != nil || hi >= 0xdc00 && hi <= 0xdfff {
		return 0, core.ErrInvalid
	}
	if !utf16.IsSurrogate(rune(hi)) {
		return 6, nil
	}
	if len(s) < 12 {
		return 0, nil
	}
	lo, err := strconv.ParseUint(s[8:12], 16, 16)
	if err != nil || s[6:8] != `\u` || utf16.DecodeRune(rune(hi), rune(lo)) == utf8.RuneError {
		return 0, core.ErrInvalid
	}
	return 12, nil
}

func validUnicode(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for {
		i := strings.IndexByte(s, '\\')
		if i < 0 {
			return true
		}
		n, err := escapeSize(s[i:])
		if err != nil || n == 0 {
			return false
		}
		s = s[i+n:]
	}
}

func (p *chatPreview) append(text string, emit func(string) error) error {
	p.packet.WriteString(text)
	if p.closed {
		return nil
	}
	s := p.packet.String()
	if p.offset == 0 {
		// Bound rescans of a non-chat or malformed header.
		const headerLimit = 1024
		p.offset = answerStart(s[:min(len(s), headerLimit)])
		if p.offset == 0 {
			p.closed = len(s) >= headerLimit
			return nil
		}
	}
	s = s[p.offset:]
	n := 0
	for n < len(s) {
		if s[n] == '"' {
			p.closed = true
			if tail := strings.Trim(s[n+1:], " \t\r\n"); tail != "" && tail != "}" {
				return core.ErrInvalid
			}
			break
		}
		if s[n] == '\\' {
			size, err := escapeSize(s[n:])
			if err != nil {
				return err
			}
			if size == 0 {
				break
			}
			n += size
			continue
		}
		if !utf8.FullRuneInString(s[n:]) {
			break
		}
		_, size := utf8.DecodeRuneInString(s[n:])
		n += size
	}
	if n == 0 {
		return nil
	}
	// Decode only newly completed JSON string bytes. Never close or decode
	// the surrounding decision object to guess at its eventual contents.
	var chunk string
	if !utf8.ValidString(s[:n]) || json.Unmarshal([]byte(`"`+s[:n]+`"`), &chunk) != nil {
		return core.ErrInvalid
	}
	p.offset += n
	p.answer.WriteString(chunk)
	return emit(p.answer.String())
}
