package hooks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// Notify execution (SPEC-ACTIONS section 4): one file, runtime GOOS
// switch, no build-tagged variants. macOS prefers the bundled
// pr-manager-notify.app helper (own bundle icon; built by
// scripts/build-notify-app.sh) and falls back to a constant
// osascript script — text travels only via env either way. Linux
// passes title/body as argv to notify-send. A caller-created 10s
// child context caps every call; the seam (Runner.ExecNotify) must
// honour ctx, and the real exec mirrors execute() (Setpgid + Wait
// goroutine + process-group kill).

const notifyTimeout = 10 * time.Second

const notifyDarwinScript = `display notification (system attribute "PR_MANAGER_NOTIFY_BODY") with title (system attribute "PR_MANAGER_NOTIFY_TITLE")`

// notifyGOOS / notifyLookPath are test seams (same-package tests
// override them to exercise the darwin/linux branches and the
// missing-tool records on any host).
var (
	notifyGOOS     = runtime.GOOS
	notifyLookPath = exec.LookPath
)

// execNotify builds the platform argv/env for one rendered notify
// and runs it under a 10s child context. It returns the exit code
// (ExitCodeNotRun on any failure to run) and the pinned Error string
// ("" when the notifier ran, whatever its exit code).
func (r *Runner) execNotify(parent context.Context, ectx engine.EventContext, vars store.VarMap, scope, title, body string) (int, string) {
	var argv []string
	switch notifyGOOS {
	case "darwin":
		if helper := notifyHelperBinary(); helper != "" {
			// Bundled helper app: own icon. Text via env only.
			argv = []string{helper}
			break
		}
		// Absent tool is a pinned record; with an injected seam the
		// fake replaces the tool entirely, so no LookPath runs.
		if r.ExecNotify == nil {
			if _, err := notifyLookPath("osascript"); err != nil {
				return ExitCodeNotRun, "notify: osascript not found in PATH"
			}
		}
		argv = []string{"osascript", "-e", notifyDarwinScript}
	case "linux":
		if r.ExecNotify == nil {
			if _, err := notifyLookPath("notify-send"); err != nil {
				return ExitCodeNotRun, "notify-send not found in PATH"
			}
		}
		argv = []string{"notify-send", "-a", "pr-manager", title, body}
	default:
		return ExitCodeNotRun, fmt.Sprintf("notify unsupported on %s", notifyGOOS)
	}
	env := envForScope(ectx, vars, scope)
	env = append(env,
		"PR_MANAGER_NOTIFY_TITLE="+title,
		"PR_MANAGER_NOTIFY_BODY="+body,
	)

	if notifyGOOS == "darwin" && len(argv) == 1 && argv[0] != "osascript" && r.ExecNotify == nil {
		// Bundle root is three levels above Contents/MacOS/<binary>.
		registerNotifyBundle(filepath.Dir(filepath.Dir(filepath.Dir(argv[0]))))
	}

	ctx, cancel := context.WithTimeout(parent, notifyTimeout)
	defer cancel()

	if r.ExecNotify != nil {
		code, err := r.ExecNotify(ctx, argv, env)
		if err == nil {
			return code, ""
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return ExitCodeNotRun, "notify timed out after 10s"
		}
		if errors.Is(err, context.Canceled) {
			return ExitCodeNotRun, "notify aborted: context canceled"
		}
		return ExitCodeNotRun, fmt.Sprintf("start hook command: %v", err)
	}

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = r.dir()
	cmd.Env = env
	cmd.Stdin = nil // /dev/null: stdin closed
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return ExitCodeNotRun, fmt.Errorf("start hook command: %w", err).Error()
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode(), ""
		}
		return ExitCodeNotRun, ""
	case <-ctx.Done():
		killProcessGroup(cmd)
		<-done
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return ExitCodeNotRun, "notify timed out after 10s"
		}
		return ExitCodeNotRun, "notify aborted: context canceled"
	}
}

// notifyHelperBinary returns the bundled pr-manager-notify helper
// executable when present, else "". Lookup: PR_MANAGER_NOTIFY_HELPER
// env (explicit executable path), then pr-manager-notify.app next to
// the running executable. Symlinks are evaluated first
// (Homebrew/stow/~/bin farms), matching the daemon sibling lookup:
// without it the bundle is sought beside the link, not the binary.
// "" means fall back to osascript.
func notifyHelperBinary() string {
	if p := os.Getenv("PR_MANAGER_NOTIFY_HELPER"); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	p := filepath.Join(filepath.Dir(exe), "pr-manager-notify.app", "Contents", "MacOS", "pr-manager-notify")
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

const lsregisterPath = "/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister"

var registerBundleOnce sync.Once

// registerNotifyBundle best-effort registers the helper bundle with
// LaunchServices (once per process) so macOS attributes its
// notifications — icon included — to pr-manager, not osascript.
func registerNotifyBundle(bundle string) {
	registerBundleOnce.Do(func() {
		if _, err := os.Stat(lsregisterPath); err == nil {
			_ = exec.Command(lsregisterPath, "-f", bundle).Run()
		}
	})
}
