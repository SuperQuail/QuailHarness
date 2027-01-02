package prompt

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"unicode/utf8"
)

type missingVar struct{ key string }

func (e *missingVar) Error() string { return fmt.Sprintf("%s %q", ErrMissingVar, e.key) }
func (e *missingVar) Unwrap() error { return ErrMissingVar }

// Render accepts only {{.Key}} substitutions and {{if .Key}} conditionals.
// Use the standard parser without exposing template functions or pipelines.
func Render(source string, vars map[string]string) (string, error) {
	t, err := template.New("prompt").Parse(source)
	if err != nil || len(t.Templates()) != 1 {
		return "", ErrInvalid
	}
	var out strings.Builder
	if err := renderList(&out, t.Tree.Root, vars, true); err != nil {
		return "", err
	}
	return out.String(), nil
}

func renderList(out *strings.Builder, list *parse.ListNode, vars map[string]string, active bool) error {
	if list == nil {
		return nil
	}
	for _, node := range list.Nodes {
		var pipe *parse.PipeNode
		switch n := node.(type) {
		case *parse.TextNode:
			if active {
				out.Write(n.Text)
			}
			continue
		case *parse.ActionNode:
			pipe = n.Pipe
		case *parse.IfNode:
			pipe = n.Pipe
		default:
			return ErrInvalid
		}
		if len(pipe.Decl) != 0 || len(pipe.Cmds) != 1 || len(pipe.Cmds[0].Args) != 1 {
			return ErrInvalid
		}
		field, ok := pipe.Cmds[0].Args[0].(*parse.FieldNode)
		if !ok || len(field.Ident) != 1 {
			return ErrInvalid
		}
		key := field.Ident[0]
		value, ok := vars[key]
		if active && !ok {
			return &missingVar{key}
		}
		if cond, ok := node.(*parse.IfNode); ok {
			if err := renderList(out, cond.List, vars, active && value != ""); err != nil {
				return err
			}
			if err := renderList(out, cond.ElseList, vars, active && value == ""); err != nil {
				return err
			}
		} else if active {
			out.WriteString(value)
		}
	}
	return nil
}

func FromFile(path string) (string, error) { return sourceText(os.ReadFile(path)) }

func FromFS(files fs.FS, name string) (string, error) {
	if files == nil {
		return "", ErrInvalid
	}
	return sourceText(fs.ReadFile(files, name))
}

func sourceText(b []byte, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", ErrInvalid
	}
	return string(b), nil
}

func Heading(level int, text string) string {
	return strings.Repeat("#", min(6, max(1, level))) + " " + text
}

func List(items ...string) string         { return list(items, false) }
func NumberedList(items ...string) string { return list(items, true) }

func list(items []string, numbered bool) string {
	var lines []string
	for _, item := range items {
		if strings.TrimSpace(item) == "" {
			continue
		}
		prefix := "- "
		if numbered {
			prefix = strconv.Itoa(len(lines)+1) + ". "
		}
		lines = append(lines, prefix+item)
	}
	return strings.Join(lines, "\n")
}

func Join(parts ...string) string {
	var nonempty []string
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			nonempty = append(nonempty, part)
		}
	}
	return strings.Join(nonempty, "\n\n")
}

func CodeBlock(lang, text string) string {
	if strings.ContainsAny(lang, "\r\n\x60") {
		lang = ""
	}
	width, count := 3, 0
	for _, r := range text {
		if r == '\x60' {
			count++
			width = max(width, count+1)
		} else {
			count = 0
		}
	}
	fence := strings.Repeat("\x60", width)
	return fence + lang + "\n" + text + "\n" + fence
}

var xmlName = regexp.MustCompile(`^[\pL_][\pL\pN_.-]*$`)

var contentEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// EscapeContent keeps line breaks and quotes readable inside an XML text
// node while preventing the payload from introducing new markup.
func EscapeContent(text string) string {
	return contentEscapes.Replace(text)
}

func XML(tag, text string) (string, error) {
	if !xmlName.MatchString(tag) {
		return "", ErrInvalid
	}
	var out bytes.Buffer
	if err := xml.EscapeText(&out, []byte(text)); err != nil {
		return "", err
	}
	return "<" + tag + ">" + out.String() + "</" + tag + ">", nil
}

func JSON(value any) (string, error) {
	b, err := json.Marshal(value)
	return string(b), err
}
