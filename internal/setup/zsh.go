package setup

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/cockroachdb/errors"
)

const UserProcess = "__vpsetuper_user_process"

const ohMyZshInstaller = "https://raw.githubusercontent.com/ohmyzsh/ohmyzsh/master/tools/install.sh"

const defaultPathExport = "export PATH=$HOME/bin:$HOME/.local/bin:/usr/local/bin:$PATH"

var (
	pathAssignment  = regexp.MustCompile(`(^|[[:space:];])((PATH|path)\+?=|export[[:space:]]+PATH([[:space:];]|$))`)
	themeMention    = regexp.MustCompile(`\bZSH_THEME\+?=`)
	themeAssignment = regexp.MustCompile(`^(export[[:space:]]+)?ZSH_THEME=(["']?[a-zA-Z0-9_.-]*["']?)([[:space:]]*(#.*)?)$`)
	shellAssignment = regexp.MustCompile(`^(export[[:space:]]+)?(ZSH|ZDOTDIR)=([^[:space:];]+)([[:space:]]*(#.*)?)$`)
	locationMention = regexp.MustCompile(`\b(ZSH|ZDOTDIR)\+?=`)
	loadCommand     = regexp.MustCompile(`^(source|\.)[[:space:]]+([^[:space:];]+)([[:space:]]*(#.*)?)$`)
	safeShellPath   = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)
)

func (s *setup) userProcess(ctx context.Context, action string) error {
	path, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = binary.Close() }()
	// The fd also works when sudo was invoked from a private working directory.
	out, err := s.run(ctx, command{
		name: "/proc/self/fd/3", args: []string{UserProcess, action},
		files: []*os.File{binary}, user: &s.user, timeout: 2 * downloadTimeout,
	})
	if out != "" {
		_, _ = fmt.Fprint(s.log, out)
	}
	return err
}

func RunUserProcess(ctx context.Context, action string) error {
	if action != "check" && action != "apply" {
		return errors.New("unknown user configuration action")
	}
	entry, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return err
	}
	run := func(ctx context.Context, spec command) (string, error) {
		spec.env = append(spec.env, "HOME="+entry.HomeDir, "USER="+entry.Username, "LOGNAME="+entry.Username)
		return systemRun(ctx, spec)
	}
	return configureZsh(ctx, entry.HomeDir, uint32(os.Geteuid()), action, run)
}

type zshLayout struct {
	home, dotdir, zshDir string
	rc, env              fileSnapshot
	installed            bool
	rcChecks             []int
}

func configureZsh(ctx context.Context, home string, uid uint32, action string, run runner) error {
	layout, err := inspectZsh(home, uid)
	if err != nil {
		return err
	}
	if action == "check" {
		return nil
	}
	env := []string{"HOME=" + home, "ZDOTDIR=" + layout.dotdir, "ZSH=" + layout.zshDir}
	verify := func(path string) error {
		_, err := run(ctx, command{name: "zsh", args: []string{"-f", "-n", path}, env: env})
		return err
	}
	if layout.rc.info != nil {
		if err := verify(layout.rc.path); err != nil {
			return err
		}
	}
	if err := layout.checkPrefixes(ctx, run, env); err != nil {
		return err
	}
	if !layout.installed {
		if err := installOhMyZsh(ctx, run, env, layout.zshDir); err != nil {
			return err
		}
	}
	template, err := os.ReadFile(filepath.Join(layout.zshDir, "templates/zshrc.zsh-template"))
	if err != nil {
		return err
	}
	for _, name := range []string{"oh-my-zsh.sh", "themes/alanpeabody.zsh-theme"} {
		path := filepath.Join(layout.zshDir, name)
		file, err := snapshot(path, uid)
		if err != nil {
			return err
		}
		if file.info == nil {
			return errors.Errorf("oh my zsh installer did not create %s", path)
		}
	}
	input := string(layout.rc.data)
	if layout.rc.info == nil {
		input = string(template)
		if layout.zshDir != filepath.Join(home, ".oh-my-zsh") {
			input = strings.Replace(input, `export ZSH="$HOME/.oh-my-zsh"`, `export ZSH=`+quoteShell(layout.zshDir), 1)
		}
	}
	result, _, err := editZshrc(input, layout)
	if err != nil {
		return errors.Wrapf(err, "%s", layout.rc.path)
	}
	return layout.rc.write([]byte(result), 0644, true, verify)
}

func inspectZsh(home string, uid uint32) (zshLayout, error) {
	layout := zshLayout{home: home, dotdir: home}
	if !filepath.IsAbs(home) || filepath.Clean(home) == "/" {
		return layout, errors.New("invalid home directory")
	}
	if err := userDirectory(home, uid, false); err != nil {
		return layout, err
	}
	env, err := snapshot(filepath.Join(home, ".zshenv"), uid)
	if err != nil {
		return layout, err
	}
	layout.env = env
	settings, err := readShellLocations(env, home, home)
	if err != nil {
		return layout, err
	}
	if settings["ZDOTDIR"] != "" {
		layout.dotdir = settings["ZDOTDIR"]
	}
	if err := userDirectory(layout.dotdir, uid, false); err != nil {
		return layout, err
	}
	rc, err := snapshot(filepath.Join(layout.dotdir, ".zshrc"), uid)
	if err != nil {
		return layout, err
	}
	layout.rc = rc
	rcSettings, err := readShellLocations(rc, home, layout.dotdir)
	if err != nil {
		return layout, err
	}
	if rcSettings["ZDOTDIR"] != "" && rcSettings["ZDOTDIR"] != layout.dotdir {
		return layout, errors.Errorf("%s changes the zsh config directory during startup", rc.path)
	}
	layout.zshDir = settings["ZSH"]
	if rcSettings["ZSH"] != "" {
		layout.zshDir = rcSettings["ZSH"]
	}
	if layout.zshDir == "" {
		layout.zshDir = filepath.Join(home, ".oh-my-zsh")
	}
	// The installer assumes a directory that it can create under an existing parent.
	if err := userDirectory(filepath.Dir(layout.zshDir), uid, false); err != nil {
		return layout, err
	}
	if err := userDirectory(layout.zshDir, uid, true); err != nil {
		return layout, err
	}
	if _, err := os.Lstat(layout.zshDir); err == nil {
		for _, name := range []string{"oh-my-zsh.sh", "themes/alanpeabody.zsh-theme", "templates/zshrc.zsh-template"} {
			path := filepath.Join(layout.zshDir, name)
			file, readErr := snapshot(path, uid)
			if readErr != nil {
				return layout, readErr
			}
			if file.info == nil {
				return layout, errors.Errorf("%s exists but is missing %s", layout.zshDir, name)
			}
		}
		layout.installed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return layout, err
	}
	if rc.info != nil {
		_, checks, err := editZshrc(string(rc.data), layout)
		if err != nil {
			return layout, errors.Wrapf(err, "%s", rc.path)
		}
		layout.rcChecks = checks
	}
	return layout, nil
}

func userDirectory(path string, uid uint32, optional bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && optional {
		return nil
	}
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != uid || info.Mode().Perm()&0022 != 0 {
		return errors.Errorf("%s: expected a directory owned by uid %d with safe permissions", path, uid)
	}
	return nil
}

func installOhMyZsh(ctx context.Context, run runner, env []string, installDir string) error {
	dir, err := os.MkdirTemp("/tmp", "vpsetuper-ohmyzsh-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	script := filepath.Join(dir, "install.sh")
	_, err = run(ctx, command{name: "curl", args: curlArgs(ohMyZshInstaller, script), timeout: downloadTimeout})
	if err != nil {
		return err
	}
	fmt.Printf("Installing Oh My Zsh in %s\n", installDir)
	installerEnv := append(append([]string{}, env...), "ZDOTDIR="+dir, "GIT_CONFIG_GLOBAL=/dev/null")
	_, err = run(ctx, command{
		name: "sh", args: []string{script, "--unattended", "--keep-zshrc"}, env: installerEnv,
		timeout: downloadTimeout, dir: dir,
	})
	return err
}

func curlArgs(url, path string) []string {
	return []string{"-q", "-fsSL", "--proto", "=https", "--proto-redir", "=https",
		"--connect-timeout", "15", "--max-time", "180", "--output", path, url}
}

func readShellLocations(file fileSnapshot, home, dotdir string) (map[string]string, error) {
	result := make(map[string]string)
	for i, line := range strings.Split(string(file.data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || !locationMention.MatchString(line) {
			continue
		}
		match := shellAssignment.FindStringSubmatch(line)
		if match == nil || result[match[2]] != "" {
			return nil, errors.Errorf("%s:%d: ambiguous zsh install or config directory assignment", file.path, i+1)
		}
		path, err := shellLocation(match[3], home, dotdir)
		if err != nil {
			return nil, errors.Wrapf(err, "%s:%d", file.path, i+1)
		}
		result[match[2]] = path
	}
	return result, nil
}

func shellLocation(raw, home, dotdir string) (string, error) {
	// Single quotes are literals. Expand just the conventional home prefixes.
	value := strings.Trim(raw, "\"'")
	if !strings.HasPrefix(raw, "'") {
		for _, prefix := range []struct{ token, dir string }{
			{"${HOME}", home}, {"$HOME", home}, {"~", home}, {"${ZDOTDIR}", dotdir}, {"$ZDOTDIR", dotdir},
		} {
			if prefix.token == "~" && strings.HasPrefix(raw, "\"") {
				continue
			}
			if value == prefix.token || strings.HasPrefix(value, prefix.token+"/") {
				suffix := strings.TrimPrefix(value, prefix.token)
				if suffix == "" || safeShellPath.MatchString(suffix) {
					return filepath.Clean(prefix.dir + suffix), nil
				}
			}
		}
	}
	if filepath.IsAbs(value) && safeShellPath.MatchString(value) && filepath.Clean(value) != "/" {
		return filepath.Clean(value), nil
	}
	return "", errors.Errorf("cannot safely resolve shell path %q", raw)
}

func quoteShell(path string) string {
	return "'" + strings.ReplaceAll(path, "'", "'\"'\"'") + "'"
}

func editZshrc(input string, layout zshLayout) (string, []int, error) {
	lines := strings.Split(strings.TrimSuffix(input, "\n"), "\n")
	if input == "" {
		lines = nil
	}
	theme, source, path, zsh := -1, -1, -1, -1
	customPath := false
	var checks []int
	for i, original := range lines {
		line := strings.TrimSpace(original)
		if strings.HasPrefix(line, "#") {
			if strings.TrimSpace(strings.TrimPrefix(line, "#")) == defaultPathExport {
				if path != -1 {
					return "", nil, errors.New("multiple template path comments")
				}
				path = i
				checks = append(checks, i)
			}
			continue
		}
		if strings.Contains(line, "<<") {
			return "", nil, errors.Errorf("here-document or here-string at line %d needs manual review", i+1)
		}
		if pathAssignment.MatchString(line) {
			customPath = true
		}
		if themeMention.MatchString(line) {
			if theme != -1 || !themeAssignment.MatchString(line) {
				return "", nil, errors.Errorf("ambiguous zsh theme assignment at line %d", i+1)
			}
			theme = i
			checks = append(checks, i)
		}
		if match := shellAssignment.FindStringSubmatch(line); match != nil {
			if match[2] == "ZSH" {
				zsh = i
			}
			checks = append(checks, i)
		}
		if strings.Contains(line, "oh-my-zsh.sh") {
			match := loadCommand.FindStringSubmatch(line)
			if source != -1 || match == nil || !layout.knownOhMyZshSource(match[2]) {
				return "", nil, errors.Errorf("ambiguous oh my zsh source at line %d", i+1)
			}
			source = i
			checks = append(checks, i)
		}
	}
	if source >= 0 && zsh > source {
		return "", nil, errors.New("zsh install directory is assigned after oh my zsh is loaded")
	}

	themeLine := `ZSH_THEME="alanpeabody"`
	if theme >= 0 {
		match := themeAssignment.FindStringSubmatch(strings.TrimSpace(lines[theme]))
		indent := strings.TrimLeft(lines[theme], " \t")
		themeLine = lines[theme][:len(lines[theme])-len(indent)] + match[1] + themeLine + match[3]
	}
	result := make([]string, 0, len(lines)+4)
	if path == -1 && !customPath {
		result = append(result, defaultPathExport)
	}
	for i, line := range lines {
		switch i {
		case source:
			if zsh == -1 {
				result = append(result, layout.zshExport())
			}
			if theme == -1 || theme > source {
				result = append(result, themeLine)
			}
			result = append(result, line)
		case theme:
			if source == -1 || theme < source {
				result = append(result, themeLine)
			}
		case path:
			trimmed := strings.TrimLeft(line, " \t")
			result = append(result, line[:len(line)-len(trimmed)]+defaultPathExport)
		default:
			result = append(result, line)
		}
	}
	if source == -1 {
		if zsh == -1 {
			result = append(result, layout.zshExport())
		}
		if theme == -1 {
			result = append(result, themeLine)
		}
		result = append(result, `source "$ZSH/oh-my-zsh.sh"`)
	}
	return strings.Join(result, "\n") + "\n", checks, nil
}

func (layout zshLayout) zshExport() string {
	if layout.zshDir == filepath.Join(layout.home, ".oh-my-zsh") {
		return `export ZSH="$HOME/.oh-my-zsh"`
	}
	return "export ZSH=" + quoteShell(layout.zshDir)
}

func (layout zshLayout) knownOhMyZshSource(raw string) bool {
	path := strings.Trim(raw, "\"'")
	resolved, _ := shellLocation(raw, layout.home, layout.dotdir)
	if resolved == filepath.Join(layout.zshDir, "oh-my-zsh.sh") {
		return true
	}
	return !strings.HasPrefix(raw, "'") &&
		(path == "$ZSH/oh-my-zsh.sh" || path == "${ZSH}/oh-my-zsh.sh")
}

func (layout zshLayout) checkPrefixes(ctx context.Context, run runner, env []string) error {
	for _, file := range []fileSnapshot{layout.env, layout.rc} {
		lines := strings.Split(string(file.data), "\n")
		var checks []int
		if file.path == layout.rc.path {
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
				return errors.Errorf("%s:%d: shell continuation makes this edit ambiguous", file.path, i+1)
			}
			prefix := strings.Join(lines[:i], "\n") + "\n"
			if _, err := run(ctx, command{name: "zsh", args: []string{"-f", "-n"}, stdin: strings.NewReader(prefix), env: env}); err != nil {
				return errors.Wrapf(err, "%s:%d: shell configuration needs review", file.path, i+1)
			}
		}
	}
	return nil
}
