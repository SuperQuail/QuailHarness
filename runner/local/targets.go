package local

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Recognize simple literal paths for approval UX only. Never evaluate shell
// expressions or use an unrecognized command as grounds to relax isolation.
func outsideCommand(root, dir string, in command, trusted ...TrustedDirectory) bool {
	// Bound metadata reads even for a script containing millions of words.
	// Lexical escape detection continues after the link budget is exhausted.
	budget := 128
	script := in.Command
	if len(in.Argv) > 0 {
		name := strings.TrimSuffix(filepath.Base(strings.ToLower(in.Argv[0])), ".exe")
		args := in.Argv[1:]
		switch name {
		case "cmd", "bash", "sh", "pwsh", "powershell":
			for i, a := range args {
				if i+1 < len(args) && (strings.EqualFold(a, "/c") || a == "-c" || a == "-lc" || strings.EqualFold(a, "-command")) {
					script = args[i+1]
					args = args[i+2:]
					break
				}
			}
		}
		for _, arg := range args {
			if outsideTarget(root, dir, arg, &budget, trusted...) {
				return true
			}
		}
	}
	// Strip quotes while preserving spaces inside literal filenames. Skip the
	// executable at the start of each pipeline stage, including absolute names.
	var word strings.Builder
	var quote rune
	program := true
	flush := func() bool {
		if word.Len() == 0 {
			return false
		}
		s := word.String()
		word.Reset()
		if program {
			program = false
			return false
		}
		return outsideTarget(root, dir, s, &budget, trusted...)
	}
	for _, c := range script {
		if quote != 0 {
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case ' ', '\t', '\r', '\n', ';', '|', '&', '>', '<':
			if flush() {
				return true
			}
			switch c {
			case '\n', ';', '|', '&':
				program = true
			case '>', '<':
				program = false
			}
		default:
			word.WriteRune(c)
		}
	}
	return flush()
}

func outsideTarget(root, dir, arg string, budget *int, trusted ...TrustedDirectory) bool {
	if key, value, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(key, "-") {
		arg = value
	}
	if arg == "" || arg == "/dev/null" || strings.EqualFold(arg, "nul") || strings.ContainsAny(arg, "$`%") || (len(arg) == 2 && arg[0] == '/' && strings.ContainsAny(arg[1:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")) {
		return false
	}
	if !strings.ContainsAny(arg, `/\:`) && arg != ".." {
		// A bare name can only escape via a link in the working directory.
		if *budget == 0 || len(arg) > 255 || strings.HasPrefix(arg, "-") {
			return false
		}
	}
	if strings.HasPrefix(arg, `\\`) || strings.HasPrefix(arg, "//") {
		return true
	}
	if runtime.GOOS != "windows" && len(arg) >= 3 && arg[1] == ':' && (arg[2] == '/' || arg[2] == '\\') {
		return true
	}
	arg = strings.ReplaceAll(arg, `\`, "/")
	if strings.HasPrefix(arg, "~/") {
		return true
	}
	if filepath.IsAbs(arg) {
		// Preserve .. until links in preceding components have been resolved.
		volume := filepath.VolumeName(arg)
		dir = volume + string(filepath.Separator)
		arg = arg[len(volume):]
	} else if strings.HasPrefix(arg, "/") || filepath.VolumeName(arg) != "" {
		return true
	}
	target := filepath.Join(dir, arg)
	for _, d := range trusted {
		if checkpointInside(d.Path, target) && d.valid() {
			return false
		}
	}
	// Resolve existing ancestors even when the final output does not exist.
	// Limit filesystem work for pathological inputs; the sandbox remains final.
	rel, err := filepath.Rel(root, filepath.Join(dir, arg))
	if err != nil || !filepath.IsLocal(rel) {
		return true
	}
	if *budget == 0 || strings.Count(arg, "/") > 256 || len(arg) > 32768 {
		return false
	}
	for part := range strings.SplitSeq(arg, "/") {
		if part == "" || part == "." {
			continue
		}
		dir = filepath.Join(dir, part)
		if part == ".." || *budget == 0 {
			continue
		}
		*budget--
		fi, err := os.Lstat(dir)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			real, err := filepath.EvalSymlinks(dir)
			if err != nil {
				target, err := os.Readlink(dir)
				if err != nil {
					return false
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(dir), target)
				}
				real = target
			}
			linkRel, err := filepath.Rel(root, real)
			if err != nil || !filepath.IsLocal(linkRel) {
				return true
			}
			dir = real
		}
	}
	rel, err = filepath.Rel(root, dir)
	return err != nil || !filepath.IsLocal(rel)
}
