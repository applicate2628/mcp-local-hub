//go:build windows

package process

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// ErrProcessNotFound is the sentinel returned when the queried PID
// has no matching Win32_Process row (process exited, or PID never
// existed). Callers distinguish this from generic transport errors
// to decide between "treat as unbound" and "abort the caller".
var ErrProcessNotFound = errors.New("process: PID not found")

// lookupRetries is the retry budget for LookupProcessIdentity.
// 3 attempts spaced lookupRetryDelay apart cover AV-scanner stalls
// observed in Win11 24H2+ field reports (~600ms-1500ms).
const (
	lookupRetries    = 3
	lookupRetryDelay = 1 * time.Second
)

// lookupBackendFn is the injectable backend the retry loop drives.
// Production binds it to realLookupBackend (PowerShell primary,
// wmic fallback). Tests swap it via swapLookupBackend(t, ...) to
// exercise transient-error paths without shelling powershell.exe.
//
// It takes a context so the retry loop's per-attempt shell-out can be bounded
// by a caller deadline (LookupProcessIdentityContext) — the supervisor's F1
// port-gate worker wraps a deadline around this so one wedged host WMI cannot
// stall the single worker forever.
var lookupBackendFn = realLookupBackend

// LookupProcessIdentity resolves a Windows PID into a ProcessIdentity.
//
// Strategy:
//
//  1. Primary path: PowerShell Get-CimInstance Win32_Process.
//     Works on Win11 24H2+ where wmic.exe has been removed.
//  2. Fallback path: wmic.exe process where ProcessId=<pid>.
//     Available only after a fresh restricted language result, before
//     any FullLanguage or ambiguous PowerShell attempt in this lookup.
//  3. Retry: up to 3 attempts spaced 1s apart on transient failure.
//     Covers AV-scanner stalls observed on Win11 24H2+ field reports.
//
// Returns ErrProcessNotFound if the PID does not exist; other errors
// are wrapped with the underlying call context.
//
// Input validation rejects negative PIDs without launching a collector.
// It is a context.Background() delegate of LookupProcessIdentityContext, so the
// two entry points use the same dispatch and retry policy.
func LookupProcessIdentity(pid int) (ProcessIdentity, error) {
	return LookupProcessIdentityContext(context.Background(), pid)
}

// LookupProcessIdentityContext is the context-bounded form of
// LookupProcessIdentity. The retry loop and the underlying PowerShell/wmic
// shell-outs honor ctx: a canceled or deadline-exceeded ctx short-circuits the
// loop AND kills any in-flight child process (exec.CommandContext), so one
// wedged host WMI query cannot block the caller past its deadline. On a ctx
// deadline the caller sees ctx.Err() (DeadlineExceeded / Canceled) — the F1
// port-gate worker maps that to the unverified (fail-closed, no kill) path.
func LookupProcessIdentityContext(ctx context.Context, pid int) (ProcessIdentity, error) {
	if pid < 0 {
		return ProcessIdentity{}, fmt.Errorf("process: invalid PID %d (must be non-negative)", pid)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	backend := identityQueryUnselected
	var lastErr error
	for attempt := 1; attempt <= lookupRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return ProcessIdentity{}, err
		}
		selected, id, err := lookupBackendFn(ctx, pid, backend)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ProcessIdentity{}, ctxErr
		}
		if err == nil {
			return id, nil
		}
		// ErrProcessNotFound is terminal — retrying will not bring
		// the process back. Surface it immediately.
		if errors.Is(err, ErrProcessNotFound) {
			return ProcessIdentity{}, err
		}
		// ctx cancellation is terminal too — a deadline that fired mid-attempt
		// must not consume more of the retry budget.
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return ProcessIdentity{}, err
		}
		// After WMIC fails, the next attempt needs fresh language evidence.
		// Once PowerShell has been attempted or its status is ambiguous,
		// a later restriction cannot authorize WMIC.
		if selected == identityQueryPowerShell || (selected == identityQueryUnselected && !errors.Is(err, errIdentityCollectorsUnavailable)) {
			backend = identityQueryPowerShell
		}
		lastErr = err
		if attempt < lookupRetries {
			// Context-aware backoff: abandon the wait the instant ctx fires.
			select {
			case <-ctx.Done():
				return ProcessIdentity{}, ctx.Err()
			case <-time.After(lookupRetryDelay):
			}
		}
	}
	return ProcessIdentity{}, fmt.Errorf("process: lookup PID %d failed after %d attempts: %w", pid, lookupRetries, lastErr)
}

// These transport seams are replaced only in tests.
var (
	runPowerShellIdentityCommandFn = runPowerShellIdentityCommand
	lookupViaWmicFn                = lookupViaWmic
)

// wmicPathLookupFn is the injectable PATH probe for wmic.exe. Tests
// swap it to simulate "wmic present" vs "wmic absent" hosts without
// touching the real filesystem. Production defaults to exec.LookPath.
var wmicPathLookupFn = func() error {
	_, err := exec.LookPath("wmic.exe")
	return err
}

func realLookupBackend(ctx context.Context, pid int, backend identityQueryBackend) (identityQueryBackend, ProcessIdentity, error) {
	selected, out, err := queryQualifiedPowerShellIdentity(ctx, backend, scalarPowerShellIdentityScript(pid))
	if err != nil {
		if errors.Is(err, errIdentityCollectorsUnavailable) {
			err = fmt.Errorf("resolve PID %d: %w", pid, err)
		}
		return selected, ProcessIdentity{}, err
	}
	if selected == identityQueryWMIC {
		id, err := lookupViaWmicFn(ctx, pid)
		return selected, id, err
	}
	id, err := parsePowerShellIdentity(out, pid)
	return selected, id, err
}

// An explicit language restriction can select WMIC before the operation
// commits to PowerShell. An actual CIM failure cannot select WMIC.
func queryQualifiedPowerShellIdentity(ctx context.Context, backend identityQueryBackend, query string) (identityQueryBackend, []byte, error) {
	selected, out, err := runQualifiedPowerShellIdentityCommand(ctx, query)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return identityQueryUnselected, nil, ctxErr
	}
	if backend == identityQueryPowerShell && selected != identityQueryPowerShell {
		if err == nil {
			err = errors.New("process: PowerShell language mode became restricted during identity lookup")
		}
		return backend, nil, err
	}
	if err != nil || selected == identityQueryPowerShell {
		return selected, out, err
	}

	wmicErr := wmicPathLookupFn()
	if err := ctx.Err(); err != nil {
		return identityQueryUnselected, nil, err
	}
	if wmicErr != nil {
		return identityQueryUnselected, nil, errIdentityCollectorsUnavailable
	}
	return identityQueryWMIC, nil, nil
}

// psCimRecord mirrors the JSON shape produced by ConvertTo-Json
// -Compress on a single Win32_Process row. Field names match the
// PS Select-Object projection.
type psCimRecord struct {
	Name             string `json:"Name"`
	CommandLine      string `json:"CommandLine"`
	ExecutablePath   string `json:"ExecutablePath"`
	CreationDateUnix int64  `json:"CreationDateUnix"`
}

// CIM exposes local CreationDate values. DateTimeOffset converts them to
// integral UTC seconds without going through a locale-formatted number.
const powerShellIdentityCreationDate = "@{Name='CreationDateUnix';Expression={[int64]([System.DateTimeOffset]::new($_.CreationDate).ToUnixTimeSeconds())}}"

func scalarPowerShellIdentityScript(pid int) string {
	return fmt.Sprintf(
		"Get-CimInstance -ClassName Win32_Process -Filter 'ProcessId=%d' | "+
			"Select-Object Name, CommandLine, ExecutablePath, "+
			powerShellIdentityCreationDate+" | ConvertTo-Json -Compress",
		pid,
	)
}

func parsePowerShellIdentity(out []byte, pid int) (ProcessIdentity, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" || trimmed == "null" {
		return ProcessIdentity{}, ErrProcessNotFound
	}

	// ConvertTo-Json emits a single object for one match. The
	// Win32_Process filter on ProcessId is unique, so we don't
	// expect arrays — but defend against unexpected array shapes by
	// trying object decode first, then array if that fails.
	var rec psCimRecord
	if err := json.Unmarshal([]byte(trimmed), &rec); err != nil {
		var arr []psCimRecord
		if errArr := json.Unmarshal([]byte(trimmed), &arr); errArr != nil {
			return ProcessIdentity{}, fmt.Errorf("powershell JSON decode: %w (raw=%q)", err, trimmed)
		}
		if len(arr) == 0 {
			return ProcessIdentity{}, ErrProcessNotFound
		}
		rec = arr[0]
	}

	return identityFromCIMRecord(pid, rec), nil
}

func identityFromCIMRecord(pid int, rec psCimRecord) ProcessIdentity {
	return ProcessIdentity{
		PID:              pid,
		Basename:         rec.Name,
		CommandLine:      rec.CommandLine,
		ExecutablePath:   rec.ExecutablePath,
		CreationDateUnix: rec.CreationDateUnix,
	}
}

// lookupViaWmic is the legacy fallback for hosts where PowerShell is
// CLM-locked but wmic.exe is still installed (pre-24H2 builds and
// older LTSC channels). Output format: /format:csv emits a header
// line followed by Node,CommandLine,CreationDate,ExecutablePath,Name.
//
// wmic CreationDate format is the WMI DATETIME string
// `yyyymmddHHMMSS.mmmmmm+UTCminutes`. parsing is fragile but adequate
// for the fallback role.
func lookupViaWmic(ctx context.Context, pid int) (ProcessIdentity, error) {
	cmd := exec.CommandContext(ctx, "wmic.exe", "process", "where",
		fmt.Sprintf("ProcessId=%d", pid),
		"get", "Name,CommandLine,CreationDate,ExecutablePath",
		"/format:csv",
	)
	NoConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("wmic process: %w", err)
	}

	return parseWmicIdentityCSV(out, pid)
}

func parseWmicIdentityCSV(out []byte, pid int) (ProcessIdentity, error) {
	records, err := ReadWmicCSVRecords(strings.NewReader(string(out)))
	if err != nil {
		return ProcessIdentity{}, fmt.Errorf("wmic process parse: %w", err)
	}

	var header WmicCSVHeader
	headerOK := false
	var row map[string]string
	for _, record := range records {
		if !headerOK {
			var ok bool
			header, ok = ParseWmicCSVHeader(record, "Node", "CommandLine", "CreationDate", "ExecutablePath", "Name")
			if ok {
				headerOK = true
			}
			continue
		}
		parsed, ok := ParseWmicProcessCSVRecord(record, header)
		if !ok {
			continue
		}
		row = parsed
		break
	}
	if !headerOK || row == nil {
		return ProcessIdentity{}, ErrProcessNotFound
	}
	createdUnix, _ := normalizeWmicCreationDate(row["CreationDate"], wmicCreationLegacyScalar)

	name := row["Name"]
	cmdLine := row["CommandLine"]
	exePath := row["ExecutablePath"]
	if name == "" && cmdLine == "" && exePath == "" {
		return ProcessIdentity{}, ErrProcessNotFound
	}

	return identityFromCIMRecord(pid, psCimRecord{Name: name, CommandLine: cmdLine, ExecutablePath: exePath, CreationDateUnix: createdUnix}), nil
}

const (
	powerShellIdentityReady      = "MCPHUB_IDENTITY_READY"
	powerShellIdentityRestricted = "MCPHUB_IDENTITY_RESTRICTED"
	powerShellIdentityQuerying   = "MCPHUB_IDENTITY_QUERYING"

	powerShellIdentityLanguageGate = `
if ($ExecutionContext.SessionState.LanguageMode -ne 'FullLanguage') {
	'` + powerShellIdentityRestricted + `'
	exit 0
}
`
	powerShellIdentityQualification = powerShellIdentityLanguageGate + `
try {
	$null = Get-CimInstance -ClassName Win32_Process -Filter 'ProcessId=0' | Select-Object ProcessId | ConvertTo-Json -Compress
	if (-not $?) {
		'` + powerShellIdentityRestricted + `'
		exit 0
	}
} catch {
	'` + powerShellIdentityRestricted + `'
	exit 0
}
'` + powerShellIdentityReady + `'
`
)

// ProbePowerShellCLM checks FullLanguage and CIM capability. An explicit
// restriction returns (false, nil); a transport failure returns an error.
func ProbePowerShellCLM() (bool, error) {
	backend, _, err := runQualifiedPowerShellIdentityCommand(context.Background(), "")
	return backend == identityQueryPowerShell, err
}

func runQualifiedPowerShellIdentityCommand(ctx context.Context, query string) (identityQueryBackend, []byte, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	script := powerShellIdentityQualification
	if query != "" {
		// Emit readiness only after both collection and projection complete.
		// A successful scalar query with no rows emits an explicit JSON null.
		script = powerShellIdentityLanguageGate + "'" + powerShellIdentityQuerying + "'\n" +
			"$ErrorActionPreference='Stop'\n$identityPayload = & {\n" + query + "\n}\n" +
			"if ($null -eq $identityPayload) { $identityPayload = 'null' }\n" +
			"'" + powerShellIdentityReady + "'\n$identityPayload"
	}
	out, err := runPowerShellIdentityCommandFn(ctx, script)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return 0, nil, ctxErr
	}
	line, payload, hasMarker := bytes.Cut(out, []byte("\n"))
	if hasMarker {
		switch string(bytes.TrimSuffix(line, []byte("\r"))) {
		case powerShellIdentityReady:
			if query == "" {
				if err != nil {
					return identityQueryPowerShell, nil, fmt.Errorf("powershell Get-CimInstance: %w", err)
				}
				return identityQueryPowerShell, payload, nil
			}
		case powerShellIdentityQuerying:
			if query != "" {
				if err != nil {
					return identityQueryPowerShell, nil, fmt.Errorf("powershell Get-CimInstance Win32_Process after FullLanguage qualification: %w", err)
				}
				completion, jsonPayload, ok := bytes.Cut(payload, []byte("\n"))
				if ok && string(bytes.TrimSuffix(completion, []byte("\r"))) == powerShellIdentityReady && len(bytes.TrimSpace(jsonPayload)) != 0 {
					return identityQueryPowerShell, jsonPayload, nil
				}
				return identityQueryPowerShell, nil, errors.New("process: PowerShell CIM query completion or result missing")
			}
		case powerShellIdentityRestricted:
			if err == nil && len(bytes.TrimSpace(payload)) == 0 {
				return identityQueryWMIC, nil, nil
			}
		}
	}
	if err == nil {
		err = errors.New("missing or invalid capability result")
	}
	return 0, nil, fmt.Errorf("process: PowerShell CLM probe failed: %w", err)
}

func runPowerShellIdentityCommand(ctx context.Context, script string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	NoConsole(cmd)
	return cmd.Output()
}
