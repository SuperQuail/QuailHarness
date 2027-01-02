package approval

import "strings"

// shellHints never grants a query binding. Only fields on the original
// command can reach the literal fast path. Do not expand variables, resolve
// substitutions, interpret a here-document or run any part of the command.
func shellHints(text, cwd string, in command) Operation {
	if words := fields(text); len(words) > 0 {
		return analyze(words, cwd, in, true)
	}
	steps, compound := literalSteps(text)
	if len(steps) == 0 {
		if compound {
			return Operation{Category: "compound", Steps: []string{Unknown}}
		}
		return Operation{Category: Unknown}
	}
	op := Operation{Category: "compound"}
	for _, step := range steps {
		if len(step) == 0 {
			continue
		}
		name := strings.ToLower(step[0])
		if name == "cd" || name == "chdir" || name == "pushd" || name == "popd" || name == "set-location" || name == "push-location" || name == "pop-location" {
			// A later relative path is no longer anchored to the original directory.
			op.Steps = append(op.Steps, Unknown)
			break
		}
		next := analyze(step, cwd, in, true)
		if !compound {
			if next.Query != "" {
				return Operation{Category: Unknown}
			}
			return next
		}
		op.Steps = append(op.Steps, next.Category)
		op.Probes = append(op.Probes, next.Probes...)
		op.Targets = append(op.Targets, next.Targets...)
		op.TestFilters = append(op.TestFilters, next.TestFilters...)
	}
	return op
}

// This deliberately recognizes only complete words and a small set of
// separators. A quoted operand may contain a regex or a space. A quote never
// turns a shell expression into a trusted program identity.
func literalSteps(s string) ([][]string, bool) {
	compound := strings.ContainsAny(s, ";\r\n") || strings.Contains(s, "&&") || strings.Contains(s, "||")
	if len(s) > 32<<10 {
		return nil, compound
	}
	split := false
	var result [][]string
	var args []string
	finish := func() {
		if len(args) > 0 {
			result = append(result, args)
			args = nil
		}
	}
	for i := 0; i < len(s); {
		if len(result) >= 8 || len(args) >= 128 {
			return nil, compound
		}
		switch s[i] {
		case ' ', '\t':
			i++
			continue
		case ';', '\r', '\n':
			split = true
			finish()
			i++
			continue
		case '&', '|':
			if i+1 >= len(s) || s[i+1] != s[i] {
				return nil, compound
			}
			split = true
			finish()
			i += 2
			continue
		}
		var word strings.Builder
		for i < len(s) && !strings.ContainsRune(" \t;\r\n&|", rune(s[i])) {
			ch := s[i]
			i++
			if ch == '\'' || ch == '"' {
				end := strings.IndexByte(s[i:], ch)
				if end < 0 {
					return nil, compound
				}
				quoted := s[i : i+end]
				if strings.ContainsAny(quoted, "\r\n\x00") || ch == '"' && strings.ContainsAny(quoted, "$`\\") {
					return nil, compound
				}
				word.WriteString(quoted)
				i += end + 1
			} else {
				if ch < 33 || ch > 126 || strings.ContainsRune("$`\\<>(){}*?#!%^", rune(ch)) {
					return nil, compound
				}
				word.WriteByte(ch)
			}
		}
		args = append(args, word.String())
	}
	finish()
	return result, split
}
