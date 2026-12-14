// Package api — supervisor-liveness scheduled-task install surface
// (v0.6 redesign spec §15 P1-b / §5.x Phase 3a + 3b).
//
// The liveness task is the v0.6 owner-death recovery: it drives `mcphub
// supervise --ensure-alive` every ~1 minute; that action probes the
// flock-authoritative SupervisorRunningUnderStateDir and, when no supervisor
// holds the lock, relaunches the owner via the autostart task.
//
// Phase 3a added it ALONGSIDE the still-present v0.4.x watchdog; Phase 3b
// (spec §5 Phase C/D) then DELETED the watchdog engine, leaving the liveness
// task as the sole maintenance-task install surface. This file therefore also
// hosts the canonical-exe / current-user resolvers migrated out of the deleted
// watchdog-side files plus the legacy watchdog observation and uninstall paths.
package api

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os/user"
	"strings"
	"unicode/utf16"

	"mcp-local-hub/internal/scheduler"
)

// livenessWorkingDir returns the directory portion of the canonical mcphub
// executable path for the liveness task's <WorkingDirectory> element.
//
// It must NOT use filepath.Dir: path/filepath is OS-specific, so on a
// non-Windows host filepath.Dir of a Windows-shaped path
// ("C:\Users\…\bin\mcphub.exe") finds no '/' separator and returns "." —
// which makes the rendered XML differ by host OS and fails the
// cross-platform liveness test. The liveness task is a Windows-GA surface
// (scheduler.New() returns "not implemented" on POSIX), but its XML must
// render identically on any host so the test asserts one expected output.
//
// Splitting on the LAST separator of either kind ('\' or '/') yields the
// correct parent dir for both the Windows canonical path (backslash) and
// the POSIX canonical path (forward slash), independent of the host OS's
// filepath separator. A path with no separator returns itself verbatim
// (the original filepath.Dir(".")-style fallback never applied to a real
// absolute exe path).
func livenessWorkingDir(exePath string) string {
	if i := strings.LastIndexAny(exePath, `\/`); i >= 0 {
		return exePath[:i]
	}
	return exePath
}

// canonicalMcphubPathFn is the canonical-mcphub-path resolver used by the
// scheduled-task install Command field. Use the fixed local installation,
// not the running Product or npm payload. Tests: inject a stub via
// SetTestCanonicalMcphubPathFn (testhooks.go).
//
// Migrated here from watchdog_xml_validator.go when the v0.6 redesign
// (spec §5 Phase D) deleted the watchdog engine — InstallLivenessTask
// (below) is the surviving consumer of both resolvers, so they live with
// the task they install rather than in deleted watchdog-side files.
var canonicalMcphubPathFn = LocalInstallMcphubPath

// currentWindowsUserFn is the current-user resolver used by the
// scheduled-task install principal field. Production:
// defaultCurrentWindowsUser() (strips DOMAIN\\ prefix from
// user.Current().Username). Tests: inject via SetTestCurrentWindowsUserFn.
var currentWindowsUserFn = defaultCurrentWindowsUser

// defaultCurrentWindowsUser returns the bare username of the running
// process, stripping the DOMAIN\\ prefix Windows attaches to
// user.Current().Username.
func defaultCurrentWindowsUser() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", fmt.Errorf("user.Current: %w", err)
	}
	name := u.Username
	if i := strings.LastIndex(name, "\\"); i >= 0 {
		name = name[i+1:]
	}
	return name, nil
}

// LivenessTaskName is the canonical scheduled-task name installed alongside
// the daemon tasks by `mcphub setup` (Phase 3a). Kept as a package-level
// constant so callers reference one literal.
const LivenessTaskName = "\\mcp-local-hub-liveness"

// LivenessTaskResult identifies the outcome of EnsureLivenessTask. It is an
// internal transaction result, not a public CLI state string or task-generation
// authority.
type LivenessTaskResult string

const (
	LivenessTaskUnchanged LivenessTaskResult = "unchanged"
	LivenessTaskCreated   LivenessTaskResult = "created-from-absent"
	// LivenessTaskReplaced is retained for old receipts; EnsureLivenessTask no
	// longer replaces an occupied name and RestoreLivenessTask refuses it.
	LivenessTaskReplaced LivenessTaskResult = "replaced-with-prior-xml"
)

// LivenessTaskReceipt records creation or an unchanged observation. Neither an
// acknowledged creation nor matching XML permits deletion by task name.
type LivenessTaskReceipt struct {
	Result LivenessTaskResult
}

var ErrLivenessTaskRollbackConflict = errors.New("api: liveness task rollback conflict")

// LivenessTaskPostImportStage identifies a failure after Task Scheduler has
// accepted liveness XML creation. The type name is kept for existing callers.
type LivenessTaskPostImportStage string

const (
	LivenessTaskPostImportReadback      LivenessTaskPostImportStage = "readback"
	LivenessTaskPostImportSemanticDrift LivenessTaskPostImportStage = "semantic-drift"
)

// LivenessTaskPostImportError preserves the original post-create failure and,
// when necessary, the refusal or failure to confirm the prior absent state.
type LivenessTaskPostImportError struct {
	Stage    LivenessTaskPostImportStage
	Cause    error
	Rollback error
}

func (e *LivenessTaskPostImportError) Error() string {
	if e.Rollback != nil {
		return fmt.Sprintf("liveness task post-create %s failure: %v; rollback incomplete: %v", e.Stage, e.Cause, e.Rollback)
	}
	return fmt.Sprintf("liveness task post-create %s failure: %v", e.Stage, e.Cause)
}

func (e *LivenessTaskPostImportError) Unwrap() []error {
	if e.Rollback == nil {
		return []error{e.Cause}
	}
	return []error{e.Cause, e.Rollback}
}

func (e *LivenessTaskPostImportError) LivenessTaskPostImportStage() string {
	return string(e.Stage)
}

func (e *LivenessTaskPostImportError) LivenessTaskRollbackError() error {
	return e.Rollback
}

// InstallLivenessTask is the idempotent install of the supervisor-liveness
// scheduled task: resolve the canonical mcphub.exe path + the current Windows
// user, render the liveness XML via scheduler.BuildLivenessXML, encode it
// for Task Scheduler's XML parser, and create it only under an absent name.
//
// CLI-level concerns (admin-elevation refusal, audit entry, interactive
// confirm) live in the CLI layer that calls this (runSetupWatchdog rides the
// same state-dir-sanity + elevation gates); this API method is the
// scheduler execution owner.
//
// On Linux/macOS scheduler.New() returns "not implemented" so this fails
// loud at the scheduler call — the liveness task is a Windows-GA capability
// in v0.6.
func (a *API) InstallLivenessTask() error {
	_, err := a.EnsureLivenessTask()
	return err
}

var livenessPrincipalSIDFn = livenessPrincipalSID

// EnsureLivenessTask accepts a matching liveness definition or creates one after
// confirmed absence. It retains and refuses an observed differing definition.
// The caller proves the separate supervisor target; this owner never mutates it.
func (a *API) EnsureLivenessTask() (LivenessTaskReceipt, error) {
	return a.ensureLivenessTask(nil)
}

// livenessIncumbent admits a Product path only while its installed identity
// remains held. It cannot affect the command used when creating a new task.
type livenessIncumbent func(launcher string, matches func(product string) (bool, error)) (bool, error)

func (a *API) ensureLivenessTask(incumbent livenessIncumbent) (LivenessTaskReceipt, error) {
	canonicalExe, err := canonicalMcphubPathFn()
	if err != nil {
		return LivenessTaskReceipt{}, err
	}
	userName, err := currentWindowsUserFn()
	if err != nil {
		return LivenessTaskReceipt{}, err
	}
	principalSID, err := livenessPrincipalSIDFn()
	if err != nil {
		return LivenessTaskReceipt{}, fmt.Errorf("liveness principal SID: %w", err)
	}
	workingDir := livenessWorkingDir(canonicalExe)
	sch, err := newScheduler()
	if err != nil {
		return LivenessTaskReceipt{}, err
	}
	return ensureLivenessTaskResolvedWithIncumbent(canonicalExe, workingDir, principalSID, userName, sch, incumbent)
}

// ensureLivenessTaskResolved owns the existing scheduler transaction after
// composition has resolved every ambient input. Tests use this local seam with
// synthetic identities; it adds no alternate mutation path.
func ensureLivenessTaskResolved(canonicalExe, workingDir, principalSID, userName string, sch scheduler.Scheduler) (LivenessTaskReceipt, error) {
	return ensureLivenessTaskResolvedWithIncumbent(canonicalExe, workingDir, principalSID, userName, sch, nil)
}

func ensureLivenessTaskResolvedWithIncumbent(canonicalExe, workingDir, principalSID, userName string, sch scheduler.Scheduler, incumbent livenessIncumbent) (LivenessTaskReceipt, error) {
	prior, exportErr := sch.ExportXML(LivenessTaskName)
	receipt := LivenessTaskReceipt{}
	if exportErr != nil {
		if !errors.Is(exportErr, scheduler.ErrTaskNotFound) || len(prior) != 0 {
			cause := fmt.Errorf("snapshot liveness task: %w", exportErr)
			if len(prior) != 0 {
				cause = errors.Join(cause, refuseSchedulerTaskReplacement(LivenessTaskName, prior))
			}
			return receipt, cause
		}
	} else {
		if difference := livenessTaskDifference(prior, canonicalExe, workingDir, principalSID, userName); difference != nil {
			var admissionErr error
			if incumbent != nil && difference.Field == livenessTaskFieldActionCommand {
				var retained bool
				retained, admissionErr = incumbent(canonicalExe, func(product string) (bool, error) {
					if product == "" || product == canonicalExe || livenessTaskDifference(prior, product, workingDir, principalSID, userName) != nil {
						return false, nil
					}
					// Recheck under the admitted Product's held file identities;
					// the first Scheduler observation may have gone stale.
					current, err := sch.ExportXML(LivenessTaskName)
					if len(current) != 0 {
						prior = current
					}
					if err != nil {
						return false, fmt.Errorf("recheck incumbent liveness task: %w", err)
					}
					if currentDifference := livenessTaskDifference(current, product, workingDir, principalSID, userName); currentDifference != nil {
						return false, currentDifference
					}
					return true, nil
				})
				if retained && admissionErr == nil {
					receipt.Result = LivenessTaskUnchanged
					return receipt, nil
				}
			}
			return receipt, errors.Join(difference, admissionErr, refuseSchedulerTaskReplacement(LivenessTaskName, prior))
		}
		receipt.Result = LivenessTaskUnchanged
		return receipt, nil
	}
	creator, ok := sch.(scheduler.XMLCreator)
	if !ok {
		return receipt, fmt.Errorf("create liveness task XML: %w", scheduler.ErrNotImplemented)
	}
	xmlBytes := scheduler.EncodeXMLUTF16LEBOM(scheduler.BuildLivenessXML(canonicalExe, workingDir, principalSID, userName))
	if err := creator.CreateXMLIfAbsent(LivenessTaskName, xmlBytes); err != nil {
		return receipt, errors.Join(fmt.Errorf("create liveness task: %w", err), rollbackInstallTaskCreation(sch, LivenessTaskName))
	}
	receipt.Result = LivenessTaskCreated
	settled, err := sch.ExportXML(LivenessTaskName)
	if err != nil {
		return receipt, livenessTaskPostImportFailure(sch, receipt, LivenessTaskPostImportReadback, fmt.Errorf("read back liveness task: %w", err))
	}
	if difference := livenessTaskDifference(settled, canonicalExe, workingDir, principalSID, userName); difference != nil {
		return receipt, livenessTaskPostImportFailure(sch, receipt, LivenessTaskPostImportSemanticDrift, fmt.Errorf("liveness task definition drifted after creation: %w", difference))
	}
	return receipt, nil
}

func livenessTaskPostImportFailure(sch scheduler.Scheduler, receipt LivenessTaskReceipt, stage LivenessTaskPostImportStage, cause error) error {
	return &LivenessTaskPostImportError{
		Stage:    stage,
		Cause:    cause,
		Rollback: restoreLivenessTaskSnapshot(sch, receipt),
	}
}

// RestoreLivenessTask confirms prior absence or retains and refuses the current
// occupant. A creation receipt cannot authorize deletion or replacement by name.
func (a *API) RestoreLivenessTask(receipt LivenessTaskReceipt) error {
	if receipt.Result == LivenessTaskUnchanged {
		return nil
	}
	sch, err := newScheduler()
	if err != nil {
		return err
	}
	return restoreLivenessTaskSnapshot(sch, receipt)
}

// restoreLivenessTaskSnapshot uses the existing absence-only rollback owner.
// It never turns an XML observation into authority over a task generation.
func restoreLivenessTaskSnapshot(sch scheduler.Scheduler, receipt LivenessTaskReceipt) error {
	switch receipt.Result {
	case LivenessTaskCreated:
		if err := rollbackInstallTaskCreation(sch, LivenessTaskName); err != nil {
			return errors.Join(ErrLivenessTaskRollbackConflict, err)
		}
		return nil
	case LivenessTaskReplaced:
		return fmt.Errorf("%w: old replacement receipt has no generation authority: %w", ErrLivenessTaskRollbackConflict, ErrSchedulerReplacementUnowned)
	default:
		return fmt.Errorf("%w: receipt has no replaceable liveness task state", ErrLivenessTaskRollbackConflict)
	}
}

type LivenessTaskDifferenceField string

const (
	livenessTaskFieldDefinition                         LivenessTaskDifferenceField = "definition"
	livenessTaskFieldPrincipalCount                     LivenessTaskDifferenceField = "principal.count"
	livenessTaskFieldPrincipalUser                      LivenessTaskDifferenceField = "principal.user"
	livenessTaskFieldPrincipalLogonType                 LivenessTaskDifferenceField = "principal.logon_type"
	livenessTaskFieldPrincipalRunLevel                  LivenessTaskDifferenceField = "principal.run_level"
	livenessTaskFieldCalendarTriggerCount               LivenessTaskDifferenceField = "trigger.calendar.count"
	livenessTaskFieldCalendarStartBoundary              LivenessTaskDifferenceField = "trigger.calendar.start_boundary"
	livenessTaskFieldCalendarEndBoundary                LivenessTaskDifferenceField = "trigger.calendar.end_boundary"
	livenessTaskFieldCalendarEnabled                    LivenessTaskDifferenceField = "trigger.calendar.enabled"
	livenessTaskFieldCalendarRepetitionInterval         LivenessTaskDifferenceField = "trigger.calendar.repetition.interval"
	livenessTaskFieldCalendarRepetitionDuration         LivenessTaskDifferenceField = "trigger.calendar.repetition.duration"
	livenessTaskFieldCalendarDaysInterval               LivenessTaskDifferenceField = "trigger.calendar.schedule_by_day.days_interval"
	livenessTaskFieldCalendarStopAtDurationEnd          LivenessTaskDifferenceField = "trigger.calendar.repetition.stop_at_duration_end"
	livenessTaskFieldLogonTriggerCount                  LivenessTaskDifferenceField = "trigger.logon.count"
	livenessTaskFieldLogonTriggerUser                   LivenessTaskDifferenceField = "trigger.logon.user"
	livenessTaskFieldLogonStartBoundary                 LivenessTaskDifferenceField = "trigger.logon.start_boundary"
	livenessTaskFieldLogonDelay                         LivenessTaskDifferenceField = "trigger.logon.delay"
	livenessTaskFieldLogonEndBoundary                   LivenessTaskDifferenceField = "trigger.logon.end_boundary"
	livenessTaskFieldLogonTriggerEnabled                LivenessTaskDifferenceField = "trigger.logon.enabled"
	livenessTaskFieldSettingsEnabled                    LivenessTaskDifferenceField = "settings.enabled"
	livenessTaskFieldSettingsExecutionTimeLimit         LivenessTaskDifferenceField = "settings.execution_time_limit"
	livenessTaskFieldSettingsMultipleInstancesPolicy    LivenessTaskDifferenceField = "settings.multiple_instances_policy"
	livenessTaskFieldSettingsRunOnlyIfIdle              LivenessTaskDifferenceField = "settings.run_only_if_idle"
	livenessTaskFieldSettingsRunOnlyIfNetworkAvailable  LivenessTaskDifferenceField = "settings.run_only_if_network_available"
	livenessTaskFieldSettingsDisallowStartIfOnBatteries LivenessTaskDifferenceField = "settings.disallow_start_if_on_batteries"
	livenessTaskFieldSettingsStopIfGoingOnBatteries     LivenessTaskDifferenceField = "settings.stop_if_going_on_batteries"
	livenessTaskFieldSettingsStartWhenAvailable         LivenessTaskDifferenceField = "settings.start_when_available"
	livenessTaskFieldSettingsAllowHardTerminate         LivenessTaskDifferenceField = "settings.allow_hard_terminate"
	livenessTaskFieldSettingsAllowStartOnDemand         LivenessTaskDifferenceField = "settings.allow_start_on_demand"
	livenessTaskFieldActionContext                      LivenessTaskDifferenceField = "action.context"
	livenessTaskFieldActionCount                        LivenessTaskDifferenceField = "action.count"
	livenessTaskFieldActionCommand                      LivenessTaskDifferenceField = "action.command"
	livenessTaskFieldActionArguments                    LivenessTaskDifferenceField = "action.arguments"
	livenessTaskFieldActionWorkingDirectory             LivenessTaskDifferenceField = "action.working_directory"
)

// LivenessTaskDefinitionDifference identifies the first semantic field whose
// Task Scheduler readback differs from the canonical liveness definition.
type LivenessTaskDefinitionDifference struct {
	Field LivenessTaskDifferenceField
}

func (e *LivenessTaskDefinitionDifference) Error() string {
	return fmt.Sprintf("liveness task definition differs at %s", e.Field)
}

func (e *LivenessTaskDefinitionDifference) LivenessTaskDifferenceField() string {
	return string(e.Field)
}

type livenessPrincipalXML struct {
	UserID    string `xml:"UserId"`
	LogonType string `xml:"LogonType"`
	RunLevel  string `xml:"RunLevel"`
}

type livenessCalendarTriggerXML struct {
	StartBoundary string `xml:"StartBoundary"`
	EndBoundary   string `xml:"EndBoundary"`
	Enabled       string `xml:"Enabled"`
	Repetition    struct {
		Interval          string `xml:"Interval"`
		Duration          string `xml:"Duration"`
		StopAtDurationEnd string `xml:"StopAtDurationEnd"`
	} `xml:"Repetition"`
	ScheduleByDay struct {
		DaysInterval string `xml:"DaysInterval"`
	} `xml:"ScheduleByDay"`
}

type livenessLogonTriggerXML struct {
	StartBoundary string `xml:"StartBoundary"`
	Delay         string `xml:"Delay"`
	UserID        string `xml:"UserId"`
	EndBoundary   string `xml:"EndBoundary"`
	Enabled       string `xml:"Enabled"`
}

type livenessExecXML struct {
	Command          string `xml:"Command"`
	Arguments        string `xml:"Arguments"`
	WorkingDirectory string `xml:"WorkingDirectory"`
}

type livenessSettingsXML struct {
	RunOnlyIfIdle              string `xml:"RunOnlyIfIdle"`
	RunOnlyIfNetworkAvailable  string `xml:"RunOnlyIfNetworkAvailable"`
	DisallowStartIfOnBatteries string `xml:"DisallowStartIfOnBatteries"`
	StopIfGoingOnBatteries     string `xml:"StopIfGoingOnBatteries"`
	StartWhenAvailable         string `xml:"StartWhenAvailable"`
	AllowHardTerminate         string `xml:"AllowHardTerminate"`
	AllowStartOnDemand         string `xml:"AllowStartOnDemand"`
	Enabled                    string `xml:"Enabled"`
	ExecutionTimeLimit         string `xml:"ExecutionTimeLimit"`
	MultipleInstancesPolicy    string `xml:"MultipleInstancesPolicy"`
}

type livenessTaskXML struct {
	Principals      []livenessPrincipalXML
	CalendarTrigger []livenessCalendarTriggerXML
	LogonTrigger    []livenessLogonTriggerXML
	ActionContext   string
	Exec            []livenessExecXML
	Settings        livenessSettingsXML
}

func livenessTaskDifference(xmlBlob []byte, canonicalExe, workingDir, principalSID, logonAccount string) *LivenessTaskDefinitionDifference {
	actual, ok := parseLivenessTaskXML(xmlBlob)
	if !ok {
		return &LivenessTaskDefinitionDifference{Field: livenessTaskFieldDefinition}
	}
	expected, ok := parseLivenessTaskXML([]byte(scheduler.BuildLivenessXML(canonicalExe, workingDir, principalSID, logonAccount)))
	if !ok {
		return &LivenessTaskDefinitionDifference{Field: livenessTaskFieldDefinition}
	}
	difference := func(field LivenessTaskDifferenceField) *LivenessTaskDefinitionDifference {
		return &LivenessTaskDefinitionDifference{Field: field}
	}
	if len(actual.Principals) != len(expected.Principals) {
		return difference(livenessTaskFieldPrincipalCount)
	}
	principal, expectedPrincipal := actual.Principals[0], expected.Principals[0]
	if strings.TrimSpace(principal.UserID) != strings.TrimSpace(expectedPrincipal.UserID) {
		return difference(livenessTaskFieldPrincipalUser)
	}
	if principal.LogonType != expectedPrincipal.LogonType {
		return difference(livenessTaskFieldPrincipalLogonType)
	}
	if !sameLivenessRunLevel(principal.RunLevel, expectedPrincipal.RunLevel) {
		return difference(livenessTaskFieldPrincipalRunLevel)
	}
	if len(actual.CalendarTrigger) != len(expected.CalendarTrigger) {
		return difference(livenessTaskFieldCalendarTriggerCount)
	}
	calendar, expectedCalendar := actual.CalendarTrigger[0], expected.CalendarTrigger[0]
	if calendar.StartBoundary != expectedCalendar.StartBoundary {
		return difference(livenessTaskFieldCalendarStartBoundary)
	}
	if calendar.EndBoundary != expectedCalendar.EndBoundary {
		return difference(livenessTaskFieldCalendarEndBoundary)
	}
	if !sameLivenessTriggerEnabled(calendar.Enabled, expectedCalendar.Enabled) {
		return difference(livenessTaskFieldCalendarEnabled)
	}
	if calendar.Repetition.Interval != expectedCalendar.Repetition.Interval {
		return difference(livenessTaskFieldCalendarRepetitionInterval)
	}
	if calendar.ScheduleByDay.DaysInterval != expectedCalendar.ScheduleByDay.DaysInterval {
		return difference(livenessTaskFieldCalendarDaysInterval)
	}
	if calendar.Repetition.Duration != expectedCalendar.Repetition.Duration {
		return difference(livenessTaskFieldCalendarRepetitionDuration)
	}
	if !sameLivenessStopAtDurationEnd(calendar.Repetition.StopAtDurationEnd, expectedCalendar.Repetition.StopAtDurationEnd) {
		return difference(livenessTaskFieldCalendarStopAtDurationEnd)
	}
	if len(actual.LogonTrigger) != len(expected.LogonTrigger) {
		return difference(livenessTaskFieldLogonTriggerCount)
	}
	logon, expectedLogon := actual.LogonTrigger[0], expected.LogonTrigger[0]
	if !scheduler.WindowsUsersEquivalent(logon.UserID, expectedLogon.UserID) {
		return difference(livenessTaskFieldLogonTriggerUser)
	}
	if logon.StartBoundary != expectedLogon.StartBoundary {
		return difference(livenessTaskFieldLogonStartBoundary)
	}
	if !sameLivenessLogonDelay(logon.Delay, expectedLogon.Delay) {
		return difference(livenessTaskFieldLogonDelay)
	}
	if logon.EndBoundary != expectedLogon.EndBoundary {
		return difference(livenessTaskFieldLogonEndBoundary)
	}
	if !sameLivenessTriggerEnabled(logon.Enabled, expectedLogon.Enabled) {
		return difference(livenessTaskFieldLogonTriggerEnabled)
	}
	if !sameLivenessSettingsEnabled(actual.Settings.Enabled, expected.Settings.Enabled) {
		return difference(livenessTaskFieldSettingsEnabled)
	}
	if actual.Settings.ExecutionTimeLimit != expected.Settings.ExecutionTimeLimit {
		return difference(livenessTaskFieldSettingsExecutionTimeLimit)
	}
	if actual.Settings.MultipleInstancesPolicy != expected.Settings.MultipleInstancesPolicy {
		return difference(livenessTaskFieldSettingsMultipleInstancesPolicy)
	}
	for _, setting := range []struct {
		element, actual, expected string
		field                     LivenessTaskDifferenceField
	}{
		{"RunOnlyIfIdle", actual.Settings.RunOnlyIfIdle, expected.Settings.RunOnlyIfIdle, livenessTaskFieldSettingsRunOnlyIfIdle},
		{"RunOnlyIfNetworkAvailable", actual.Settings.RunOnlyIfNetworkAvailable, expected.Settings.RunOnlyIfNetworkAvailable, livenessTaskFieldSettingsRunOnlyIfNetworkAvailable},
		{"DisallowStartIfOnBatteries", actual.Settings.DisallowStartIfOnBatteries, expected.Settings.DisallowStartIfOnBatteries, livenessTaskFieldSettingsDisallowStartIfOnBatteries},
		{"StopIfGoingOnBatteries", actual.Settings.StopIfGoingOnBatteries, expected.Settings.StopIfGoingOnBatteries, livenessTaskFieldSettingsStopIfGoingOnBatteries},
		{"StartWhenAvailable", actual.Settings.StartWhenAvailable, expected.Settings.StartWhenAvailable, livenessTaskFieldSettingsStartWhenAvailable},
		{"AllowHardTerminate", actual.Settings.AllowHardTerminate, expected.Settings.AllowHardTerminate, livenessTaskFieldSettingsAllowHardTerminate},
		{"AllowStartOnDemand", actual.Settings.AllowStartOnDemand, expected.Settings.AllowStartOnDemand, livenessTaskFieldSettingsAllowStartOnDemand},
	} {
		if !scheduler.TaskSettingBooleanEquivalent(setting.element, setting.actual, setting.expected) {
			return difference(setting.field)
		}
	}
	if actual.ActionContext != expected.ActionContext {
		return difference(livenessTaskFieldActionContext)
	}
	if len(actual.Exec) != len(expected.Exec) {
		return difference(livenessTaskFieldActionCount)
	}
	action, expectedAction := actual.Exec[0], expected.Exec[0]
	if action.Command != expectedAction.Command {
		return difference(livenessTaskFieldActionCommand)
	}
	if action.Arguments != expectedAction.Arguments {
		return difference(livenessTaskFieldActionArguments)
	}
	if action.WorkingDirectory != expectedAction.WorkingDirectory {
		return difference(livenessTaskFieldActionWorkingDirectory)
	}
	return nil
}

// LogonTrigger Delay defaults to PT0M; PT0S also represents zero delay.
func sameLivenessLogonDelay(actual, canonical string) bool {
	actual, canonical = strings.TrimSpace(actual), strings.TrimSpace(canonical)
	return actual == canonical || canonical == "" && (actual == "PT0M" || actual == "PT0S")
}

func sameLivenessRunLevel(actual, canonical string) bool {
	actual, canonical = strings.TrimSpace(actual), strings.TrimSpace(canonical)
	return canonical == "LeastPrivilege" && (actual == "LeastPrivilege" || actual == "")
}

func sameLivenessStopAtDurationEnd(actual, canonical string) bool {
	actual, canonical = strings.TrimSpace(actual), strings.TrimSpace(canonical)
	return canonical == "false" && (actual == "false" || actual == "0" || actual == "")
}

func sameLivenessTriggerEnabled(actual, canonical string) bool {
	actual, canonical = strings.TrimSpace(actual), strings.TrimSpace(canonical)
	return (canonical == "true" || canonical == "") && (actual == "true" || actual == "1" || actual == "")
}

func sameLivenessSettingsEnabled(actual, canonical string) bool {
	actual, canonical = strings.TrimSpace(actual), strings.TrimSpace(canonical)
	return canonical == "true" && (actual == "true" || actual == "1" || actual == "")
}

func parseLivenessTaskXML(xmlBlob []byte) (livenessTaskXML, bool) {
	type taskRoot struct {
		Triggers struct {
			Calendar []livenessCalendarTriggerXML `xml:"CalendarTrigger"`
			Logon    []livenessLogonTriggerXML    `xml:"LogonTrigger"`
		} `xml:"Triggers"`
		Principals struct {
			Principal []livenessPrincipalXML `xml:"Principal"`
		} `xml:"Principals"`
		Settings livenessSettingsXML `xml:"Settings"`
		Actions  struct {
			Context string            `xml:"Context,attr"`
			Exec    []livenessExecXML `xml:"Exec"`
		} `xml:"Actions"`
	}
	if len(xmlBlob) >= 2 && xmlBlob[0] == 0xff && xmlBlob[1] == 0xfe && (len(xmlBlob)-2)%2 == 0 {
		units := make([]uint16, 0, (len(xmlBlob)-2)/2)
		for i := 2; i < len(xmlBlob); i += 2 {
			units = append(units, binary.LittleEndian.Uint16(xmlBlob[i:i+2]))
		}
		xmlBlob = []byte(string(utf16.Decode(units)))
	}
	decoder := xml.NewDecoder(bytes.NewReader(xmlBlob))
	decoder.CharsetReader = func(_ string, reader io.Reader) (io.Reader, error) { return reader, nil }
	var task taskRoot
	if err := decoder.Decode(&task); err != nil {
		return livenessTaskXML{}, false
	}
	if len(task.Principals.Principal) == 0 || len(task.Actions.Exec) == 0 ||
		task.Principals.Principal[0].UserID == "" || task.Actions.Exec[0].Command == "" || task.Actions.Exec[0].Arguments == "" {
		return livenessTaskXML{}, false
	}
	return livenessTaskXML{
		Principals:      task.Principals.Principal,
		CalendarTrigger: task.Triggers.Calendar,
		LogonTrigger:    task.Triggers.Logon,
		ActionContext:   task.Actions.Context,
		Exec:            task.Actions.Exec,
		Settings:        task.Settings,
	}, true
}

// UninstallLivenessTask is the idempotent removal of the supervisor-liveness
// scheduled task.
//
// Wired into the CLI uninstall path at internal/cli/setup.go's
// runUninstallWatchdog, INSIDE the same last-server partial-uninstall gate
// (shouldRemoveGlobalWatchdog) that authorizes the legacy-watchdog teardown:
// the liveness task is a hub-wide shared maintenance job, so it is removed only
// when the last managed server is uninstalled, never while peer servers
// remain. The call is non-fatal / idempotent there — scheduler.Delete
// returns nil for an absent task.
func (a *API) UninstallLivenessTask() error {
	sch, err := newScheduler()
	if err != nil {
		return err
	}
	return sch.Delete(LivenessTaskName)
}

// LegacyWatchdogTaskName identifies the v0.4.x scheduled task that may remain
// after the watchdog engine was removed in v0.6 (spec §5 Phase D).
const LegacyWatchdogTaskName = `\mcp-local-hub-watchdog`

// RetainLegacyWatchdogTaskForSetup reports whether setup had to leave a legacy
// watchdog registration in place. A confirmed absence is a no-op. A successful
// observation yields a refusal and a protected snapshot of the definition.
func (a *API) RetainLegacyWatchdogTaskForSetup() error {
	sch, err := newScheduler()
	if err != nil {
		return fmt.Errorf("resolve scheduler: %w", err)
	}
	priorXML, err := snapshotTaskForSchedulerUpgrade(sch, LegacyWatchdogTaskName)
	if err != nil {
		return fmt.Errorf("observe legacy watchdog definition: %w", err)
	}
	if len(priorXML) == 0 {
		return nil
	}
	return refuseSchedulerTaskReplacement(LegacyWatchdogTaskName, priorXML)
}

// RemoveLegacyWatchdogTask deletes the canonical legacy watchdog task on an
// explicit last-server uninstall. The removal is idempotent when it is absent.
func (a *API) RemoveLegacyWatchdogTask() error {
	sch, err := newScheduler()
	if err != nil {
		return err
	}
	return sch.Delete(LegacyWatchdogTaskName)
}
