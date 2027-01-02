package approval

import (
	"regexp"
	"strings"
)

// Only return a variable name for a plain, recognized assignment. For
// everything else preserve line numbers, never the rest of a sensitive line.
const sensitiveName = `(?i:pass(?:word|wd)|secret(?:[-_]?key)?|(?:access[-_]?|refresh[-_]?)?token|api[-_]?key|authorization|cookie|private[-_ ]?key|credentials?)`

var (
	privateLine     = regexp.MustCompile(sensitiveName + `\b|(?i:bearer\s+\S+|://[^/\s]*@|(?:\bsk-|\bgh[pousr]_)[\w-]{8,}|-----BEGIN )`)
	trailingComment = regexp.MustCompile(`(?:[=+]\s*|:\s+)(?://|#|/\*)`)
	assignment      = regexp.MustCompile(`^\s*(?:(?:const|let|var|export)\s+)?(\$?` + sensitiveName + `)\s*[:=]`)
)

const hidden = "[redacted]"

// redact runs before extraction, ranking or truncation. A sensitive expression
// may span lines, even when the marker isn't on the first line of a literal.
// An unclosed sensitive block hides the remaining text.
func redact(text string) (string, bool) {
	if !privateLine.MatchString(text) {
		return text, false
	}
	lines := strings.Split(text, "\n")
	for start := 0; start < len(lines); {
		end := start
		hide := false
		var quote string
		var pem bool
		depth := 0
		for {
			line := lines[end]
			if strings.Contains(line, "-----BEGIN ") {
				pem = true
			}
			hide = hide || privateLine.MatchString(line) || pem
			if pem {
				if strings.Contains(line, "-----END ") {
					pem = false
				}
			} else {
				var delta int
				quote, delta = scanLine(line, quote)
				if !hide && (quote == "\"" || quote == "'") {
					quote = ""
				}
				// Scope delimiter matching to sensitive expressions, not an entire
				// function containing a sensitive line.
				if hide {
					depth += delta
				}
			}
			if end+1 >= len(lines) || (!pem && quote == "" && !(hide && (depth > 0 || continued(line)))) {
				break
			}
			end++
		}
		if hide {
			name := assignment.FindStringSubmatch(lines[start])
			for i := start; i <= end; i++ {
				lines[i] = hidden
			}
			if name != nil {
				lines[start] = name[1] + " = " + hidden
			}
		}
		start = end + 1
	}
	return strings.Join(lines, "\n"), true
}

func continued(line string) bool {
	s := strings.TrimSpace(line)
	return s == "" || strings.HasSuffix(s, "=") || strings.HasSuffix(s, ":") || strings.HasSuffix(s, "+") || strings.HasSuffix(s, "\\") || trailingComment.MatchString(s) || strings.HasPrefix(s, "//") || strings.HasPrefix(s, "#")
}

// Track multiline literals (JS templates, Python triples, PowerShell
// here-strings), comments and escaped line breaks. Keep an unmatched quote
// in a sensitive expression open, including multiline PowerShell strings.
func scanLine(line, quote string) (string, int) {
	depth := 0
	for i := 0; i < len(line); {
		rest := line[i:]
		if quote != "" {
			switch {
			case strings.HasPrefix(rest, quote):
				i += len(quote)
				quote = ""
			case line[i] == '\\' && quote != "*/":
				if i+1 == len(line) {
					return quote, depth
				}
				i += 2
			default:
				i++
			}
			continue
		}
		switch {
		case strings.HasPrefix(rest, "//") || line[i] == '#':
			return "", depth
		case strings.HasPrefix(rest, "/*"):
			quote = "*/"
			i += 2
		case strings.HasPrefix(rest, "\"\"\"") || strings.HasPrefix(rest, "'''"):
			quote = rest[:3]
			i += 3
		case (strings.HasPrefix(rest, "@\"") || strings.HasPrefix(rest, "@'")) && len(strings.TrimSpace(rest)) == 2:
			quote = rest[1:2] + "@"
			i += 2
		case line[i] == '\'' || line[i] == '"' || line[i] == '`':
			quote = rest[:1]
			i++
		default:
			switch line[i] {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				depth--
			}
			i++
		}
	}
	return quote, depth
}
