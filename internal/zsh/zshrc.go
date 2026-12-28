package zsh

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

var (
	pathAssignment  = regexp.MustCompile(`(^|[[:space:];])((PATH|path)\+?=|export[[:space:]]+PATH([[:space:];]|$))`)
	themeMention    = regexp.MustCompile(`\bZSH_THEME\+?=`)
	themeAssignment = regexp.MustCompile(`^(export[[:space:]]+)?ZSH_THEME=(["']?[a-zA-Z0-9_.-]*["']?)([[:space:]]*(#.*)?)$`)
	shellAssignment = regexp.MustCompile(`^(export[[:space:]]+)?(ZSH|ZDOTDIR)=([^[:space:];]+)([[:space:]]*(#.*)?)$`)
	locationMention = regexp.MustCompile(`\b(ZSH|ZDOTDIR)\+?=`)
	loadCommand     = regexp.MustCompile(`^(source|\.)[[:space:]]+([^[:space:];]+)([[:space:]]*(#.*)?)$`)
	safeShellPath   = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)
	shellTokens     = regexp.MustCompile(`(?:'[^']*'|"([^"\\]|\\.)*"|\\.|[^"'\\[:space:];&|(){}#])+|[;&|(){}]|#.*`)
)

func readShellLocations(file fileutil.Snapshot, home, dotdir string) (map[string]string, error) {
	result := make(map[string]string)

	for i, line := range strings.Split(file.Text(), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || !locationMention.MatchString(line) {
			continue
		}

		match := shellAssignment.FindStringSubmatch(line)
		if match == nil || result[match[2]] != "" {
			return nil, errors.Errorf("%s:%d: ambiguous zsh install or config directory assignment", file.Path(), i+1)
		}

		path, err := shellLocation(match[3], home, dotdir)
		if err != nil {
			return nil, errors.Wrapf(err, "%s:%d", file.Path(), i+1)
		}

		result[match[2]] = path
	}

	return result, nil
}

func shellLocation(raw, home, dotdir string) (string, error) {
	// Single quotes are literals. Expand just the conventional home prefixes.
	value := strings.Trim(raw, "\"'")
	if !strings.HasPrefix(raw, "'") {
		if expanded := expandShellPath(value, home, dotdir, !strings.HasPrefix(raw, "\"")); expanded != "" {
			return expanded, nil
		}
	}

	if filepath.IsAbs(value) && safeShellPath.MatchString(value) && filepath.Clean(value) != "/" {
		return filepath.Clean(value), nil
	}

	return "", errors.Errorf("cannot safely resolve shell path %q", raw)
}

func expandShellPath(value, home, dotdir string, allowTilde bool) string {
	for _, prefix := range []struct{ token, dir string }{
		{"${HOME}", home}, {"$HOME", home}, {"~", home}, {"${ZDOTDIR}", dotdir}, {"$ZDOTDIR", dotdir},
	} {
		if prefix.token == "~" && !allowTilde {
			continue
		}

		if value != prefix.token && !strings.HasPrefix(value, prefix.token+"/") {
			continue
		}

		suffix := strings.TrimPrefix(value, prefix.token)
		if suffix == "" || safeShellPath.MatchString(suffix) {
			return filepath.Clean(prefix.dir + suffix)
		}
	}

	return ""
}

func quoteShell(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
}

type zshrcStatements struct {
	theme, source, path, zshAssignment int
	customPath                         bool
	checks                             []int
}

func editZshrc(input string, layout zshLayout) (string, []int, error) {
	var lines []string
	if input != "" {
		lines = strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	}

	statements := zshrcStatements{theme: -1, source: -1, path: -1, zshAssignment: -1}
	for i, line := range lines {
		err := statements.scanLine(strings.TrimSpace(line), i, layout)
		if err != nil {
			return "", nil, err
		}
	}

	if statements.source >= 0 && statements.zshAssignment > statements.source {
		return "", nil, errors.New("zsh install directory is assigned after oh my zsh is loaded")
	}

	end := statements.source
	if end == -1 {
		end = len(lines)
	}

	for i, line := range lines[:end] {
		if exitsBeforeSource(line) {
			return "", nil, errors.Errorf("shell control flow before oh my zsh at line %d needs manual review", i+1)
		}
	}

	result := statements.rewrite(lines, layout)

	return strings.Join(result, "\n") + "\n", statements.checks, nil
}

func exitsBeforeSource(line string) bool {
	commandPosition := true
	unquote := strings.NewReplacer("'", "", `"`, "", `\`, "")

	for _, token := range shellTokens.FindAllString(line, -1) {
		switch token {
		case ";", "&", "|", "(", ")", "{", "}":
			commandPosition = true

			continue
		}

		if strings.HasPrefix(token, "#") {
			break
		}

		if !commandPosition {
			continue
		}

		if strings.HasPrefix(token, "$'") {
			token = token[1:]
		}

		switch unquote.Replace(token) {
		case "return", "exit", "logout", "exec":
			return true
		case "if", "elif", "then", "else", "do", "while", "until", "builtin", "command", "noglob", "nocorrect", "!":
			continue
		}

		commandPosition = false
	}

	return false
}

func (statements *zshrcStatements) scanLine(line string, index int, layout zshLayout) error {
	if strings.HasPrefix(line, "#") {
		return statements.scanComment(line, index)
	}

	if strings.Contains(line, "<<") {
		return errors.Errorf("here-document or here-string at line %d needs manual review", index+1)
	}

	statements.customPath = statements.customPath || pathAssignment.MatchString(line)
	if themeMention.MatchString(line) {
		if statements.theme >= 0 || !themeAssignment.MatchString(line) {
			return errors.Errorf("ambiguous zsh theme assignment at line %d", index+1)
		}

		statements.theme = index
		statements.checks = append(statements.checks, index)
	}

	if match := shellAssignment.FindStringSubmatch(line); match != nil {
		if match[2] == "ZSH" {
			statements.zshAssignment = index
		}

		statements.checks = append(statements.checks, index)
	}

	if strings.Contains(line, ohMyZshScript) {
		return statements.scanSource(line, index, layout)
	}

	return nil
}

func (statements *zshrcStatements) scanComment(line string, index int) error {
	if strings.TrimSpace(strings.TrimPrefix(line, "#")) != defaultPathExport {
		return nil
	}

	if statements.path >= 0 {
		return errors.New("multiple template path comments")
	}

	statements.path = index
	statements.checks = append(statements.checks, index)

	return nil
}

func (statements *zshrcStatements) scanSource(line string, index int, layout zshLayout) error {
	match := loadCommand.FindStringSubmatch(line)
	if statements.source >= 0 || match == nil || !layout.knownOhMyZshSource(match[2]) {
		return errors.Errorf("ambiguous oh my zsh source at line %d", index+1)
	}

	statements.source = index
	statements.checks = append(statements.checks, index)

	return nil
}

func (statements *zshrcStatements) rewrite(lines []string, layout zshLayout) []string {
	themeLine := statements.themeLine(lines)

	source := statements.source
	if source == -1 {
		source = len(lines)
		lines = append(lines, `source "$ZSH/oh-my-zsh.sh"`)
	}

	result := make([]string, 0, len(lines)+4)
	if statements.path == -1 && !statements.customPath {
		result = append(result, defaultPathExport)
	}

	for i, line := range lines {
		switch i {
		case source:
			result = statements.appendBeforeSource(result, layout, themeLine, i)
			result = append(result, line)
		case statements.theme:
			if i < source {
				result = append(result, themeLine)
			}
		case statements.path:
			trimmed := strings.TrimLeft(line, " \t")
			result = append(result, line[:len(line)-len(trimmed)]+defaultPathExport)
		default:
			result = append(result, line)
		}
	}

	return result
}

func (statements *zshrcStatements) themeLine(lines []string) string {
	const theme = `ZSH_THEME="alanpeabody"`
	if statements.theme == -1 {
		return theme
	}

	line := lines[statements.theme]
	match := themeAssignment.FindStringSubmatch(strings.TrimSpace(line))
	trimmed := strings.TrimLeft(line, " \t")

	return line[:len(line)-len(trimmed)] + match[1] + theme + match[3]
}

func (statements *zshrcStatements) appendBeforeSource(result []string, layout zshLayout, themeLine string, line int) []string {
	if statements.zshAssignment == -1 {
		result = append(result, layout.zshExport())
	}

	if statements.theme == -1 || statements.theme > line {
		result = append(result, themeLine)
	}

	return result
}

func (layout *zshLayout) zshExport() string {
	if layout.zshDir == filepath.Join(layout.home, ohMyZshDir) {
		return `export ZSH="$HOME/.oh-my-zsh"`
	}

	return "export ZSH=" + quoteShell(layout.zshDir)
}

func (layout *zshLayout) knownOhMyZshSource(raw string) bool {
	path := strings.Trim(raw, "\"'")

	resolved, _ := shellLocation(raw, layout.home, layout.dotdir)
	if resolved == filepath.Join(layout.zshDir, ohMyZshScript) {
		return true
	}

	return !strings.HasPrefix(raw, "'") &&
		(path == "$ZSH/oh-my-zsh.sh" || path == "${ZSH}/oh-my-zsh.sh")
}

func (layout *zshLayout) checkPrefixes(ctx context.Context, run command.Runner, env []string) error {
	for _, file := range []fileutil.Snapshot{layout.env, layout.rc} {
		lines := strings.Split(file.Text(), "\n")

		var checks []int
		if file.Path() == layout.rc.Path() {
			checks = layout.rcChecks
		} else {
			for i, line := range lines {
				if shellAssignment.MatchString(strings.TrimSpace(line)) {
					checks = append(checks, i)
				}
			}
		}

		for _, i := range checks {
			// A prefix ending inside a function, conditional or quote is incomplete.
			if i > 0 && strings.HasSuffix(strings.TrimRight(lines[i-1], " \t"), "\\") {
				return errors.Errorf("%s:%d: shell continuation makes this edit ambiguous", file.Path(), i+1)
			}

			prefix := strings.Join(lines[:i], "\n") + "\n"

			_, err := run(ctx, command.Spec{
				Name: zshBinary, Args: []string{"-f", "-n"}, Stdin: strings.NewReader(prefix), Env: env,
			})
			if err != nil {
				return errors.Wrapf(err, "%s:%d: shell configuration needs review", file.Path(), i+1)
			}
		}
	}

	return nil
}
