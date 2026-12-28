package zsh

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
)

const UserProcess = "__vpsetuper_user_process"

const (
	ohMyZshRepository = "https://github.com/ohmyzsh/ohmyzsh.git"
	ohMyZshCommit     = "3655f0065ddc5d5c53211581de215a3d7f95ed5b"

	zshBinary         = "zsh"
	checkAction       = "check"
	applyAction       = "apply"
	defaultPathExport = "export PATH=$HOME/bin:$HOME/.local/bin:/usr/local/bin:$PATH"
	ohMyZshDir        = ".oh-my-zsh"
	ohMyZshScript     = "oh-my-zsh.sh"
	ohMyZshTheme      = "themes/alanpeabody.zsh-theme"
	zshrcTemplate     = "templates/zshrc.zsh-template"
)

func Check(ctx context.Context, target account.Account, log io.Writer) error {
	return runUserProcess(ctx, target, log, checkAction)
}

func Configure(ctx context.Context, target account.Account, log io.Writer) error {
	return runUserProcess(ctx, target, log, applyAction)
}

func runUserProcess(ctx context.Context, target account.Account, log io.Writer, action string) error {
	path, err := os.Executable()
	if err != nil {
		return errors.Wrap(err, "find vpsetuper executable")
	}

	binary, err := os.Open(path)
	if err != nil {
		return errors.Wrap(err, "open vpsetuper executable")
	}

	defer func() { _ = binary.Close() }()
	// The fd also works when sudo was invoked from a private working directory.
	out, err := command.Run(ctx, command.Spec{
		Name: "/proc/self/fd/3", Args: []string{UserProcess, action},
		Files: []*os.File{binary}, User: &target, Timeout: 2 * command.DownloadTimeout,
	})
	if out != "" {
		_, _ = fmt.Fprint(log, out)
	}

	return errors.Wrap(err, "run shell setup as the selected user")
}

func RunUserProcess(ctx context.Context, action string) error {
	if action != checkAction && action != applyAction {
		return errors.New("unknown user configuration action")
	}

	entry, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return errors.Wrap(err, "look up effective account")
	}

	run := func(ctx context.Context, spec command.Spec) (string, error) {
		spec.Env = append(spec.Env, "HOME="+entry.HomeDir, "USER="+entry.Username, "LOGNAME="+entry.Username)

		return command.Run(ctx, spec)
	}

	return configureShell(ctx, entry.HomeDir, account.EffectiveUID(), action, run)
}

type zshLayout struct {
	home, dotdir, zshDir string
	rc, env              fileutil.Snapshot
	installed            bool
	rcChecks             []int
}

func configureShell(ctx context.Context, home string, uid uint32, action string, run command.Runner) error {
	layout, err := inspectZsh(home, uid)
	if err != nil {
		return err
	}

	bashrc, err := fileutil.Read(filepath.Join(home, ".bashrc"), uid)
	if err != nil {
		return errors.Wrap(err, "read bash configuration file")
	}

	if action == checkAction {
		return nil
	}

	err = configureZsh(ctx, &layout, uid, run)
	if err != nil {
		return err
	}

	return errors.Wrap(bashrc.Write([]byte(bashrcWithGoPath(bashrc.Text())), 0644, true, nil), "write updated bash configuration")
}

func configureZsh(ctx context.Context, layout *zshLayout, uid uint32, run command.Runner) error {
	env := []string{"HOME=" + layout.home, "ZDOTDIR=" + layout.dotdir, "ZSH=" + layout.zshDir}

	verify := func(path string) error {
		_, err := run(ctx, command.Spec{Name: zshBinary, Args: []string{"-f", "-n", path}, Env: env})

		return err
	}

	err := layout.checkCurrentConfig(ctx, run, env, verify)
	if err != nil {
		return err
	}

	if !layout.installed {
		err := installOhMyZsh(ctx, run, uid, layout.zshDir)
		if err != nil {
			return err
		}
	}

	input, err := layout.configInput()
	if err != nil {
		return err
	}

	err = checkOhMyZshFiles(layout.zshDir, uid, ohMyZshScript, ohMyZshTheme)
	if err != nil {
		return err
	}

	result, _, err := editZshrc(input, *layout)
	if err != nil {
		return errors.Wrapf(err, "%s", layout.rc.Path())
	}

	return errors.Wrap(layout.rc.Write([]byte(result), 0644, true, verify), "write updated zsh configuration")
}

func bashrcWithGoPath(input string) string {
	const export = `export PATH="$PATH:$HOME/go/bin"`

	for line := range strings.SplitSeq(input, "\n") {
		if strings.TrimSpace(line) == export {
			return input
		}
	}

	if input != "" {
		input = strings.TrimSuffix(input, "\n") + "\n\n"
	}

	return input + export + "\n"
}

func (layout *zshLayout) checkCurrentConfig(ctx context.Context, run command.Runner, env []string, verify func(string) error) error {
	if layout.rc.Exists() {
		err := verify(layout.rc.Path())
		if err != nil {
			return err
		}
	}

	return layout.checkPrefixes(ctx, run, env)
}

func (layout *zshLayout) configInput() (string, error) {
	template, err := os.ReadFile(filepath.Join(layout.zshDir, zshrcTemplate))
	if err != nil {
		return "", errors.Wrap(err, "read oh my zsh configuration template")
	}

	if layout.rc.Exists() {
		return layout.rc.Text(), nil
	}

	input := string(template)
	if layout.zshDir != filepath.Join(layout.home, ohMyZshDir) {
		input = strings.Replace(input, `export ZSH="$HOME/.oh-my-zsh"`, layout.zshExport(), 1)
	}

	return input, nil
}

func inspectZsh(home string, uid uint32) (zshLayout, error) {
	layout := zshLayout{home: home, dotdir: home}

	if !filepath.IsAbs(home) || filepath.Clean(home) == "/" {
		return layout, errors.New("invalid home directory")
	}

	err := userDirectory(home, uid, false)
	if err != nil {
		return layout, err
	}

	err = layout.readLocations(uid)
	if err != nil {
		return layout, err
	}

	err = layout.inspectInstallation(uid)
	if err != nil {
		return layout, err
	}

	if layout.rc.Exists() {
		_, checks, err := editZshrc(layout.rc.Text(), layout)
		if err != nil {
			return layout, errors.Wrapf(err, "%s", layout.rc.Path())
		}

		layout.rcChecks = checks
	}

	return layout, nil
}

func (layout *zshLayout) readLocations(uid uint32) error {
	const configDirVariable = "ZDOTDIR"

	const installDirVariable = "ZSH"

	env, err := fileutil.Read(filepath.Join(layout.home, ".zshenv"), uid)
	if err != nil {
		return errors.Wrap(err, "read zsh environment file")
	}

	layout.env = env

	settings, err := readShellLocations(env, layout.home, layout.home)
	if err != nil {
		return err
	}

	if settings[configDirVariable] != "" {
		layout.dotdir = settings[configDirVariable]
	}

	err = userDirectory(layout.dotdir, uid, false)
	if err != nil {
		return err
	}

	rc, err := fileutil.Read(filepath.Join(layout.dotdir, ".zshrc"), uid)
	if err != nil {
		return errors.Wrap(err, "read zsh configuration file")
	}

	layout.rc = rc

	rcSettings, err := readShellLocations(rc, layout.home, layout.dotdir)
	if err != nil {
		return err
	}

	if rcSettings[configDirVariable] != "" && rcSettings[configDirVariable] != layout.dotdir {
		return errors.Errorf("%s changes the zsh config directory during startup", rc.Path())
	}

	layout.zshDir = cmp.Or(rcSettings[installDirVariable], settings[installDirVariable], filepath.Join(layout.home, ohMyZshDir))

	return nil
}

func (layout *zshLayout) inspectInstallation(uid uint32) error {
	// The installer assumes a directory that it can create under an existing parent.
	err := userDirectory(filepath.Dir(layout.zshDir), uid, false)
	if err != nil {
		return err
	}

	err = userDirectory(layout.zshDir, uid, true)
	if err != nil {
		return err
	}

	_, err = os.Lstat(layout.zshDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return errors.Wrapf(err, "inspect oh my zsh directory %s", layout.zshDir)
	}

	err = checkOhMyZshFiles(layout.zshDir, uid, ohMyZshScript, ohMyZshTheme, zshrcTemplate)
	if err != nil {
		return err
	}

	layout.installed = true

	return nil
}

func checkOhMyZshFiles(dir string, uid uint32, names ...string) error {
	for _, name := range names {
		path := filepath.Join(dir, name)

		file, err := fileutil.Read(path, uid)
		if err != nil {
			return errors.Wrap(err, "check oh my zsh installation file")
		}

		if !file.Exists() {
			return errors.Errorf("missing oh my zsh file %s", path)
		}
	}

	return nil
}

func userDirectory(path string, uid uint32, optional bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && optional {
		return nil
	}

	if err != nil {
		return errors.Wrapf(err, "inspect zsh configuration directory %s", path)
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || stat.Uid != uid || info.Mode().Perm()&0022 != 0 {
		return errors.Errorf("%s: expected a directory owned by uid %d with safe permissions", path, uid)
	}

	return nil
}

func installOhMyZsh(ctx context.Context, run command.Runner, uid uint32, installDir string) error {
	dir, err := os.MkdirTemp(filepath.Dir(installDir), ".vpsetuper-ohmyzsh-")
	if err != nil {
		return errors.Wrap(err, "create staging directory for oh my zsh")
	}

	defer func() { _ = os.RemoveAll(dir) }()

	git := func(args ...string) (string, error) {
		options := []string{"-C", dir, "-c", "core.hooksPath=/dev/null", "-c", "transfer.fsckObjects=true"}

		return run(ctx, command.Spec{
			Name: "git", Args: slices.Concat(options, args), Timeout: command.DownloadTimeout,
			Env: []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"},
		})
	}

	_, err = git("init", "--quiet", "--template=")
	if err != nil {
		return errors.Wrap(err, "initialize oh my zsh repository")
	}

	_, err = git("fetch", "--depth=1", "--no-tags", ohMyZshRepository, ohMyZshCommit)
	if err != nil {
		return errors.Wrap(err, "fetch pinned oh my zsh revision")
	}

	revision, err := git("rev-parse", "--verify", "FETCH_HEAD^{commit}")
	if err != nil {
		return errors.Wrap(err, "verify oh my zsh revision")
	}

	if strings.TrimSpace(revision) != ohMyZshCommit {
		return errors.Errorf("unexpected oh my zsh revision %q", strings.TrimSpace(revision))
	}

	_, err = git("checkout", "--quiet", "--detach", ohMyZshCommit)
	if err != nil {
		return errors.Wrap(err, "check out verified oh my zsh revision")
	}

	err = checkOhMyZshFiles(dir, uid, ohMyZshScript, ohMyZshTheme, zshrcTemplate)
	if err != nil {
		return err
	}

	_, err = os.Lstat(installDir)
	if !errors.Is(err, os.ErrNotExist) {
		return errors.Errorf("oh my zsh directory appeared during setup: %s", installDir)
	}

	return errors.Wrapf(os.Rename(dir, installDir), "install oh my zsh in %s", installDir)
}
