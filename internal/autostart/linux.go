//go:build linux

// Linux autostart backend: writes a per-user systemd unit under
// `~/.config/systemd/user/mcphub-supervisor.service`, then enables and
// starts it via `systemctl --user enable --now`. Disable reverses the
// flow.
//
// Status uses `systemctl --user is-active` + on-disk unit comparison
// for drift detection.
package autostart

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
)

// systemctlFn is the test seam — production paths leave it pointing at
// realSystemctl, but autostart tests inject a recording fake. Returns
// (stdout, stderr, err); err is nil for exit 0, non-nil otherwise.
var systemctlFn = realSystemctl

// loginctlFn is the test seam for `loginctl <args...>` (F3 linger
// enablement). Production points at realLoginctl; tests inject a recording
// fake. Returns (stdout, stderr, err); err is nil for exit 0.
var loginctlFn = realLoginctl

// unitPathFn is the test seam for the unit-file path. Production
// resolves to `~/.config/systemd/user/mcphub-supervisor.service`.
// Tests redirect into t.TempDir().
var unitPathFn = realUnitPath

// linuxBackend is the per-OS Backend implementation. Stateless; every
// call resolves the seam state at call time so tests can swap fakes.
type linuxBackend struct{}

func newPlatformBackend() (Backend, error) {
	return &linuxBackend{}, nil
}

// realSystemctl runs `systemctl <args...>` and returns its
// (stdout, stderr, err). Non-zero exit codes surface as a non-nil
// err. `systemctl` is canonical Linux distro tooling; absence is
// rare but possible (Alpine container without systemd, WSL1 without
// the host's PID-1 service manager) — Enable downgrades to a
// best-effort unit-file write and emits a warning to stderr.
func realSystemctl(args []string) (string, string, error) {
	bin, err := exec.LookPath("systemctl")
	if err != nil {
		return "", "", fmt.Errorf("systemctl not on PATH: %w", err)
	}
	cmd := exec.Command(bin, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	return stdout.String(), stderr.String(), runErr
}

// realLoginctl runs `loginctl <args...>` and returns its (stdout, stderr,
// err). Mirrors realSystemctl. `loginctl` ships with systemd; absence (a
// non-systemd host) surfaces as a non-nil err that enableLingerBestEffort
// downgrades to a warning.
func realLoginctl(args []string) (string, string, error) {
	bin, err := exec.LookPath("loginctl")
	if err != nil {
		return "", "", fmt.Errorf("loginctl not on PATH: %w", err)
	}
	cmd := exec.Command(bin, args...)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	return stdout.String(), stderr.String(), runErr
}

// enableLingerBestEffort runs `loginctl enable-linger <user>` (F3) so the
// per-user systemd instance — and thus the mcphub supervisor `--user`
// service — keeps running when the user is NOT logged in. WITHOUT lingering a
// `--user` service is torn down at logout and only respawns at the next
// interactive login, which defeats the autostart intent on a headless / SSH /
// reboot-before-login host.
//
// Best-effort by design: enabling linger for one's OWN user succeeds without
// root on most polkit-configured systems, but some hardened/minimal hosts
// require root, and `loginctl` is absent on non-systemd hosts. Neither is
// fatal to Enable — the systemd unit is already enabled; we warn + print the
// one-line manual command and return so the autostart install still reports
// success.
func enableLingerBestEffort() {
	uname := lingerUser()
	args := []string{"enable-linger"}
	if uname != "" {
		args = append(args, uname)
	}
	if _, stderr, err := loginctlFn(args); err != nil {
		hint := "loginctl enable-linger"
		if uname != "" {
			hint += " " + uname
		}
		detail := strings.TrimSpace(stderr)
		if detail != "" {
			detail = ": " + detail
		}
		fmt.Fprintf(os.Stderr,
			"warning: could not enable systemd linger%s — the supervisor stops at logout until you run `%s` (may need sudo on hardened hosts).\n",
			detail, hint)
	}
}

// lingerUser resolves the current username for `loginctl enable-linger`.
// Returns "" when it cannot be resolved (loginctl then defaults to the
// caller's own user), so an unresolved name is never fatal.
func lingerUser() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return strings.TrimSpace(os.Getenv("USER"))
}

// realUnitPath returns the canonical per-user systemd unit path:
// `${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/mcphub-supervisor.service`.
// XDG_CONFIG_HOME is honored if set (per the XDG basedir spec); otherwise
// `$HOME/.config` is the documented default.
func realUnitPath() (string, error) {
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve HOME: %w", err)
		}
		cfg = filepath.Join(home, ".config")
	}
	return filepath.Join(cfg, "systemd", "user", "mcphub-supervisor.service"), nil
}

// linuxUnitName is the bare systemd unit name (without path) used in
// every systemctl invocation. Exported (capital) for cross-file
// reference in tests.
const linuxUnitName = "mcphub-supervisor.service"

// renderLinuxUnit produces the systemd unit body. Pure function so
// tests can call it directly to seed an on-disk shim that exactly
// matches what Enable would write.
//
// `Restart=on-failure` + `RestartSec=5` mirror the watchdog's
// 5-second retry cadence (plan §2531) so a supervisor crash is
// revived without spamming systemd's restart backoff.
func renderLinuxUnit(mcphubPath string, strictMode bool) string {
	flag := ""
	if strictMode {
		flag = " --strict-mode"
	}
	return strings.Join([]string{
		"[Unit]",
		"Description=MCP Local Hub supervisor (autostart shim, plan §2531-2541)",
		"After=default.target",
		"",
		"[Service]",
		"Type=simple",
		"ExecStart=" + quoteSystemdExecArg(mcphubPath) + " supervise" + flag,
		"Restart=on-failure",
		"RestartSec=5",
		"",
		"[Install]",
		"WantedBy=default.target",
		"",
	}, "\n")
}

// quoteSystemdExecArg double-quotes the first ExecStart token so the systemd
// command-line parser treats the whole path as ONE argument even when it
// contains spaces (e.g. `/home/me/My Apps/mcphub`). Per systemd.service(5),
// an unquoted ExecStart path with spaces is split on whitespace, so the kernel
// of systemd would try to exec `/home/me/My` with `Apps/mcphub` as argv[1] and
// the unit would fail to start. systemd honors a C-style double-quoted first
// argument and unescapes `\"` and `\\` inside it.
//
// We escape backslashes FIRST (so a later `"` -> `\"` substitution does not
// double-escape the backslash it introduces), then double-quotes. A path
// containing a literal double-quote is pathological on POSIX but handled for
// safety. Quoting a space-free path is harmless — systemd unquotes it back to
// the identical token.
func quoteSystemdExecArg(path string) string {
	escaped := strings.ReplaceAll(path, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

// Enable writes the unit file, runs `systemctl --user daemon-reload`
// followed by `systemctl --user enable --now mcphub-supervisor.service`, then
// best-effort `loginctl enable-linger` (F3) so the service survives logout.
//
// When systemctl is not on PATH (rare embedded distros, WSL1 without a
// systemd userland), the unit is still written but the systemctl
// shell-out is skipped with a stderr warning — the operator can
// hand-enable via a third-party init system or schedule a manual
// re-run after migrating to a systemd-bearing distro.
func (l *linuxBackend) Enable(opts Options) error {
	cmd, err := resolveMCPHubPath(opts)
	if err != nil {
		return err
	}
	unitPath, err := unitPathFn()
	if err != nil {
		return fmt.Errorf("resolve unit path: %w", err)
	}
	body := renderLinuxUnit(cmd, opts.StrictMode)
	if err := atomicWriteFile(unitPath, []byte(body), 0o600); err != nil {
		return fmt.Errorf("write unit: %w", err)
	}
	// daemon-reload first so the kernel of systemd picks up the new
	// unit body before enable --now references it.
	if _, _, err := systemctlFn([]string{"--user", "daemon-reload"}); err != nil {
		if isSystemctlMissing(err) {
			fmt.Fprintln(os.Stderr, "warning: systemctl not available; unit written but not enabled. Re-run `systemctl --user enable --now `"+linuxUnitName+"` once systemd is available.")
			return nil
		}
		return fmt.Errorf("systemctl daemon-reload: %w", err)
	}
	if _, _, err := systemctlFn([]string{"--user", "enable", "--now", linuxUnitName}); err != nil {
		if isSystemctlMissing(err) {
			fmt.Fprintln(os.Stderr, "warning: systemctl missing mid-call; unit written but not enabled.")
			return nil
		}
		return fmt.Errorf("systemctl enable --now: %w", err)
	}
	// F3: enable lingering so the per-user systemd instance keeps the
	// supervisor service running across logout / on a never-logged-in boot.
	// Best-effort — a linger failure does NOT fail Enable (the unit is
	// already enabled); enableLingerBestEffort warns + prints the manual
	// command instead.
	enableLingerBestEffort()
	return nil
}

// Disable stops the unit before removing its definition and then confirms
// absence. The readback does not prevent later changes by another writer.
func (l *linuxBackend) Disable() error {
	unitPath, err := unitPathFn()
	if err != nil {
		return fmt.Errorf("resolve unit path: %w", err)
	}
	// A combined disable --now can lose the stop result. Retain any
	// installed definition when stop cannot be confirmed.
	if _, _, err := systemctlFn([]string{"--user", "stop", linuxUnitName}); err != nil {
		absent, observeErr := linuxAutostartUnitAbsent(unitPath)
		if absent {
			return nil
		}
		return errors.Join(fmt.Errorf("systemctl stop %s: %w", linuxUnitName, err), observeErr)
	}
	if _, _, err := systemctlFn([]string{"--user", "disable", linuxUnitName}); err != nil {
		// Keep the definition for inspection and retry without restarting it.
		return fmt.Errorf("systemctl disable %s after stop: %w", linuxUnitName, err)
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove unit: %w", err)
	}
	// Reload after removing the definition, then observe the selected user
	// scope. A successful stop is not evidence against a later start.
	_, _, reloadErr := systemctlFn([]string{"--user", "daemon-reload"})
	absent, observeErr := linuxAutostartUnitAbsent(unitPath)
	if !absent {
		if reloadErr != nil {
			observeErr = errors.Join(observeErr, fmt.Errorf("systemctl daemon-reload: %w", reloadErr))
		}
		return errors.Join(errors.New("autostart OFF unconfirmed after unit-file removal"), observeErr)
	}
	if reloadErr != nil && !isSystemctlMissing(reloadErr) {
		fmt.Fprintf(os.Stderr, "warning: systemctl daemon-reload: %v\n", reloadErr)
	}
	return nil
}

// Status reports the autostart shim's State by inspecting the on-disk
// unit + querying `systemctl --user is-active` for liveness.
//
//   - Unit file absent → StateAbsent.
//   - Unit present + is-active=="active" + body matches opts → StateEnabledRunning.
//   - Unit present + is-active!="active" + body matches → StateEnabledStopped.
//   - Unit present + body mismatch → StateDrifted regardless of liveness.
func (l *linuxBackend) Status(opts Options) (State, error) {
	snapshot, err := l.StatusSnapshot(opts)
	return snapshot.State, err
}

// StatusSnapshot reports State plus a spec fingerprint derived from the unit
// body and systemd enabled status. It deliberately excludes is-active liveness
// so running↔stopped ticks do not look like shim spec drift.
func (l *linuxBackend) StatusSnapshot(opts Options) (StatusSnapshot, error) {
	unitPath, err := unitPathFn()
	if err != nil {
		return StatusSnapshot{State: StateAbsent}, fmt.Errorf("resolve unit path: %w", err)
	}
	body, err := os.ReadFile(unitPath)
	if err != nil {
		if os.IsNotExist(err) {
			return StatusSnapshot{State: StateAbsent}, nil
		}
		return StatusSnapshot{State: StateAbsent}, fmt.Errorf("read unit: %w", err)
	}
	enabled, err := linuxUnitEnabledStatus()
	if err != nil {
		// The unit body was read above, so the unit IS installed; an is-enabled
		// query failure (systemd unreachable / transient) must NOT collapse Status
		// to Absent. Treat enabled as unknown and let the unit-body drift
		// comparison below determine the state — failing closed (the fingerprint
		// carries enabled=unknown) rather than mis-reporting the unit as absent.
		enabled = "unknown"
	}
	spec := shimSpecFingerprint("linux", "installed=true", "enabled="+enabled, "unit="+string(body))
	want, err := resolveMCPHubPath(opts)
	if err != nil {
		return StatusSnapshot{State: StateAbsent, SpecFingerprint: spec}, err
	}
	expected := renderLinuxUnit(want, opts.StrictMode)
	if string(body) != expected {
		return StatusSnapshot{State: StateDrifted, SpecFingerprint: spec}, nil
	}
	// is-active returns exit 0 + "active" when running, exit 3 +
	// "inactive"/"failed"/"activating" otherwise. We only need the
	// stdout token to decide.
	stdout, _, _ := systemctlFn([]string{"--user", "is-active", linuxUnitName})
	if strings.TrimSpace(stdout) == "active" {
		return StatusSnapshot{State: StateEnabledRunning, SpecFingerprint: spec}, nil
	}
	return StatusSnapshot{State: StateEnabledStopped, SpecFingerprint: spec}, nil
}

func linuxUnitEnabledStatus() (string, error) {
	stdout, _, err := systemctlFn([]string{"--user", "is-enabled", linuxUnitName})
	status := strings.TrimSpace(stdout)
	if status == "" {
		if err != nil {
			return "", fmt.Errorf("systemctl is-enabled: %w", err)
		}
		return "unknown", nil
	}
	return status, nil
}

// isSystemctlMissing returns true when realSystemctl's exec.LookPath
// reported the binary as absent from PATH. Lets Enable downgrade to
// the "unit written, not enabled" warning path.
func isSystemctlMissing(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "systemctl not on PATH") || errors.Is(err, exec.ErrNotFound)
}

// linuxAutostartUnitAbsent checks the definition on both sides of the
// manager observation. Neither stderr nor a successful stop proves absence.
func linuxAutostartUnitAbsent(unitPath string) (bool, error) {
	unitPathAbsent := func() (bool, error) {
		if _, err := os.Lstat(unitPath); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("check autostart unit path: %w", err)
		}
		return true, nil
	}
	if absent, err := unitPathAbsent(); !absent {
		return false, err
	}
	out, _, err := systemctlFn([]string{"--user", "show", "--all", "--property=LoadState,ActiveState,Job", linuxUnitName})
	if err != nil {
		return false, fmt.Errorf("observe systemd unit: %w", err)
	}
	// --all prints an empty Job property when no job is queued. Match complete
	// lines so that text inside a malformed value cannot become a property.
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 3 || !slices.Contains(lines, "LoadState=not-found") ||
		!slices.Contains(lines, "ActiveState=inactive") || !slices.Contains(lines, "Job=") {
		return false, nil
	}
	// Do not miss a definition recreated while the manager replied.
	return unitPathAbsent()
}
