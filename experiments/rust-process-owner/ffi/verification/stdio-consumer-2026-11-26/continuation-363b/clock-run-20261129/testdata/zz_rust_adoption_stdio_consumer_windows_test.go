//go:build windows && amd64

package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp-local-hub/internal/buildinfo"
	"mcp-local-hub/internal/process"
)

const rustAdoptionCommit = "3ebe335a2f666a5279d7fafc31a6f4dc3feedff4"
const rustAdoptionDLLSHA = "3d26489a3a8e8e809fbff984a16f84aa8e30cd943da0025f150a7d6ecff05944"

// This experiment adds no constructor, launch, reader, or loader seam. Both
// arms use the same unmarked TestStdioOriginalHelper image and exactly the
// existing stdioRustOriginalRPC body. Only the host's linked Rust mark differs.
func TestRustAdoptionStdioConsumer(t *testing.T) {
	if os.Getenv("MCPHUB_RUST_ADOPTION") != "1" {
		t.Skip("requires the isolated real-consumer campaign")
	}
	arm := os.Getenv("MCPHUB_RUST_ADOPTION_ARM")
	if arm != "go" && arm != "rust" {
		t.Fatal("expected arm missing")
	}
	_, commit, _ := buildinfo.Get()
	if commit != rustAdoptionCommit {
		t.Fatalf("compiled source commit differs: %q", commit)
	}
	mark, markErr := buildinfo.CurrentRustOwnerSHA256()
	if arm == "go" && (mark != "" || !errors.Is(markErr, buildinfo.ErrRustOwnerBuildUnmarked)) {
		t.Fatal("Go arm is not an unmarked Product")
	}
	if arm == "rust" && (markErr != nil || mark != rustAdoptionDLLSHA) {
		t.Fatal("Rust arm lacks the exact compiled Product mark")
	}
	selected, err := process.ProductRustOwnerEnabled()
	if err != nil || selected != (arm == "rust") {
		t.Fatalf("production selection differs: selected=%t err=%v", selected, err)
	}
	exe, err := os.Executable()
	if err != nil || filepath.Base(exe) != "mcphub.exe" {
		t.Fatal("host must be the admitted mcphub.exe image")
	}
	helper := os.Getenv("MCPHUB_RUST_ADOPTION_HELPER")
	helperSHA := os.Getenv("MCPHUB_RUST_ADOPTION_HELPER_SHA256")
	root := os.Getenv("MCPHUB_RUST_ADOPTION_ROOT")
	if !filepath.IsAbs(helper) || !filepath.IsAbs(root) || len(helperSHA) != 64 {
		t.Fatal("absolute helper, case root and measured helper hash required")
	}
	helperBytes, err := os.ReadFile(helper)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(helperBytes)) != helperSHA {
		t.Fatal("shared helper image differs")
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		t.Fatalf("exclusive campaign case root missing: %v", err)
	}
	clock := newRustAdoptionClock(t)
	var clockCases []rustAdoptionRPCClock
	var results []map[string]any
	for _, name := range []string{"healthy-after-canceled-observers", "final-reply", "lifetime-cancel"} {
		var result map[string]any
		var clockCase rustAdoptionRPCClock
		if !t.Run(name, func(t *testing.T) {
			result = rustAdoptionCase(t, arm, helper, root, name, clock, &clockCase)
		}) {
			return
		}
		results = append(results, result)
		clockCases = append(clockCases, clockCase)
	}
	report := map[string]any{
		"schema":                           "rust-real-stdio-consumer-v1",
		"arm":                              arm,
		"source_commit":                    commit,
		"helper_sha256":                    helperSHA,
		"compiled_rust_mark":               mark,
		"cases":                            results,
		"case_count":                       len(results),
		"rpc_count":                        66,
		"production_launch_seams_used":     false,
		"session_setup":                    "existing-createSession-without-initialize-RPC",
		"performance_improvement_asserted": false,
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("RUST_ADOPTION_RECEIPT %s\n", raw)

	// All three original owners and their workers have closed before these
	// diagnostic probes. The original receipt and its timers keep their schema.
	readCosts := clock.readCosts()
	transitions := clock.transitions()
	clockReport := map[string]any{
		"schema":                  "rust-real-stdio-consumer-clock-diagnostic-v1",
		"arm":                     arm,
		"source_commit":           commit,
		"helper_sha256":           helperSHA,
		"compiled_rust_mark":      mark,
		"base_overlay_sha256":     "c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8",
		"qpc_frequency_hz":        clock.frequency,
		"go_origin_qpc_bracket":   clock.originBracket,
		"cases":                   clockCases,
		"read_costs":              readCosts,
		"transitions":             transitions,
		"qpc_query_failures":      clock.queryFailures,
		"probe_order":             "go-origin-before,qpc-before,original-rpc-timer-and-loop,qpc-after,go-origin-after",
		"qpc_interval_scope":      "enclosing-original-rpc-and-its-Go-timer-reads",
		"overhead_subtracted":     false,
		"clock_quantum_asserted":  false,
		"historical_cause_proved": false,
	}
	rawClock, err := json.Marshal(clockReport)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("RUST_ADOPTION_CLOCK_DIAGNOSTIC %s\n", rawClock)
	if clock.queryFailures != 0 {
		t.Errorf("clock diagnostic contains %d failed QPC queries; original closure receipt is separate", clock.queryFailures)
	}
}

func rustAdoptionCase(t *testing.T, arm, helper, root, name string, clock *rustAdoptionClock, clockCase *rustAdoptionRPCClock) map[string]any {
	t.Helper()
	caseRoot := filepath.Join(root, name)
	if err := os.Mkdir(caseRoot, 0700); err != nil {
		t.Fatalf("case directory must be new: %v", err)
	}
	mode := "echo"
	rpcCount := 1
	if name == "final-reply" {
		mode = "final"
	}
	if name == "healthy-after-canceled-observers" {
		rpcCount = 64
	}
	h, err := NewStdioHost(HostConfig{
		Command:    helper,
		Args:       []string{"-test.run=^TestStdioOriginalHelper$"},
		WorkingDir: caseRoot,
		Env:        map[string]string{stdioOriginalHelperMode: mode, stdioOriginalHelperRoot: caseRoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Observer bounds do not replace the host's 2-second stop or 5-second
	// natural drain deadline. Cancel functions release their own resources:
	// https://pkg.go.dev/context@go1.27.4#WithTimeout
	lifetime, cancelLifetime := context.WithCancel(context.Background())
	defer cancelLifetime()
	t.Cleanup(func() {
		h.mu.Lock()
		retained := h.original != nil
		h.mu.Unlock()
		if !retained {
			return
		}
		observer, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		settled, stopErr := h.StopObserved(observer)
		if stopErr != nil || !settled.Complete() {
			t.Errorf("same-owner fixture cleanup incomplete: %+v err=%v", settled, stopErr)
		}
	})
	started := time.Now()
	if err := h.Start(lifetime); err != nil {
		t.Fatal(err)
	}
	originalTestBarrier(t, filepath.Join(caseRoot, "root-ready"))
	startNS := time.Since(started).Nanoseconds()
	h.mu.Lock()
	owner := h.original
	if owner == nil || owner.original == nil || !owner.original.Created() || h.originalLaunch != nil || h.cfg.LaunchCapability != nil {
		h.mu.Unlock()
		t.Fatal("production startup did not retain its actual original owner")
	}
	original := owner.original
	identity := owner.identity
	goJob := owner.job != nil
	h.mu.Unlock()
	if !identity.Known || identity.PID <= 0 || identity.NativeBirthFILETIME == 0 || goJob != (arm == "go") {
		t.Fatal("actual original creation identity or selected backend differs")
	}
	if arm == "rust" {
		retained := stdioRustOriginalOwner(t, h)
		if retained.lifecycle != owner || retained.original != original || retained.identity != identity {
			t.Fatal("Rust receiving replaced the original owner")
		}
	}
	if name == "healthy-after-canceled-observers" {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		if source, err := h.OriginalMemberSource(canceled); source != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled source observer: source=%v err=%v", source, err)
		}
		if observed, err := h.ObserveOriginalMembers(canceled); observed != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled member observer: observation=%v err=%v", observed, err)
		}
		if stopped, err := h.StopObserved(canceled); !stopped.Pending || !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled stop observer: %+v err=%v", stopped, err)
		}
		owner.stopMu.Lock()
		stopStarted := owner.stopStarted
		owner.stopMu.Unlock()
		if stopStarted {
			t.Fatal("observer cancellation started lifetime termination")
		}
	}
	// The origin-relative Go reads enclose the QPC pair. No diagnostic call
	// is inserted between the original rpcStarted and rpcNS expressions.
	*clockCase = rustAdoptionRPCClock{Name: name, RPCCount: rpcCount}
	clockCase.GoOriginBeforeNS = time.Since(clock.origin).Nanoseconds()
	clockCase.QPCBefore = clock.read()
	rpcStarted := time.Now()
	for index := 0; index < rpcCount; index++ {
		stdioRustOriginalRPC(t, h, fmt.Sprintf("%s-%03d", name, index))
	}
	rpcNS := time.Since(rpcStarted).Nanoseconds()
	clockCase.QPCAfter = clock.read()
	clockCase.GoOriginAfterNS = time.Since(clock.origin).Nanoseconds()
	if name == "lifetime-cancel" {
		cancelLifetime()
	}
	stopStarted := time.Now()
	observer, cancelObserver := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelObserver()
	if name != "healthy-after-canceled-observers" {
		if err := originalJoin(observer, h.ChildExited()); err != nil {
			t.Fatalf("original lifetime completion not received: %v", err)
		}
	}
	settled, stopErr := h.StopObserved(observer)
	stopNS := time.Since(stopStarted).Nanoseconds()
	if stopErr != nil || !settled.Complete() || settled.NoNativeAttempt || settled.NativeSettlement == nil ||
		!settled.RootWait.Known || settled.RootWait.Error != nil || settled.OriginalIdentity != identity || settled.Deadline.IsZero() {
		t.Fatalf("same-owner terminal receiving incomplete: %+v err=%v", settled, stopErr)
	}
	if name == "final-reply" && settled.RootWait.ExitCode != 0 {
		t.Fatalf("final-reply helper exit differs: %+v", settled.RootWait)
	}
	if name == "lifetime-cancel" && !errors.Is(settled.PrimaryError, context.Canceled) {
		t.Fatalf("lifetime cancellation was lost: %v", settled.PrimaryError)
	}
	if name != "lifetime-cancel" && settled.PrimaryError != nil {
		t.Fatalf("unexpected primary error: %v", settled.PrimaryError)
	}
	if h.original != owner || owner.original != original {
		t.Fatal("terminal receiving replaced custody")
	}
	for _, done := range []<-chan struct{}{
		owner.rootDone, owner.stdoutDone, owner.stderrDone, owner.watcherDone,
		owner.lifetimeDone, owner.stopDone, owner.input.joined, h.ChildExited(),
	} {
		select {
		case <-done:
		default:
			t.Fatal("terminal result preceded an owned worker's completion")
		}
	}
	for index, file := range owner.files {
		if file == nil || file.file == nil || file.closeError != nil {
			t.Fatalf("original file %d missing or close failed", index)
		}
		if fd := file.file.Fd(); fd != uintptr(syscall.InvalidHandle) {
			t.Fatalf("original file %d retains a live Go descriptor after close", index)
		}
		// Windows Stat probes the invalidated native handle after os.File.Close.
		if _, err := file.file.Stat(); !errors.Is(err, os.ErrClosed) && !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatalf("original file %d did not report a closed state: %v", index, err)
		}
	}
	again, againErr := h.StopObserved(observer)
	if againErr != nil || !again.Complete() || !again.Deadline.Equal(settled.Deadline) ||
		again.NativeSettlement != settled.NativeSettlement || again.RootWait != settled.RootWait ||
		again.OriginalIdentity != settled.OriginalIdentity {
		t.Fatalf("repeat receiving renewed or replaced settlement: %+v err=%v", again, againErr)
	}
	native := settled.NativeSettlement.Snapshot()
	if native.Error != nil || native.RootIdentity != identity || !native.HandlesClosed || !native.RootWaitKnown || native.FinalActive != 0 ||
		!(native.OriginalJobExited || native.MembersExited && native.AccountingKnown) {
		t.Fatalf("original process/tree/handle evidence incomplete: %+v", native)
	}
	if time.Now().After(settled.Deadline) {
		t.Fatal("complete process, tree and worker evidence arrived after the original stop deadline")
	}
	clockCase.RPCNS = rpcNS
	return map[string]any{
		"name":                              name,
		"rpc_count":                         rpcCount,
		"start_ns":                          startNS,
		"rpc_ns":                            rpcNS,
		"stop_ns":                           stopNS,
		"case_ns":                           time.Since(started).Nanoseconds(),
		"original_identity":                 identity,
		"original_exit_code":                settled.RootWait.ExitCode,
		"go_job_selected":                   goJob,
		"original_job_exited":               native.OriginalJobExited,
		"members_exited":                    native.MembersExited,
		"accounting_known":                  native.AccountingKnown,
		"final_active":                      native.FinalActive,
		"handles_closed":                    native.HandlesClosed,
		"files_closed":                      6,
		"owned_completion_signals_received": 8,
		"same_original_owner":               true,
		"same_terminal_receipt":             true,
		"same_stop_deadline":                true,
		"received_before_stop_deadline":     true,
		"stop_deadline":                     settled.Deadline,
		"primary_canceled":                  errors.Is(settled.PrimaryError, context.Canceled),
		"complete":                          settled.Complete(),
	}
}

const (
	rustAdoptionClockCostSamples       = 32
	rustAdoptionClockTransitionSamples = 64
	// One twentieth of a second is a 50 ms requested observation window.
	// The integer sample cap also bounds a counter that stops advancing.
	rustAdoptionClockBudgetDivisor = 20
	rustAdoptionClockProbePause    = time.Millisecond
)

type rustAdoptionQPCRead struct {
	Ticks int64  `json:"ticks"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type rustAdoptionQPCPair struct {
	Before rustAdoptionQPCRead `json:"before"`
	After  rustAdoptionQPCRead `json:"after"`
}

type rustAdoptionRPCClock struct {
	Name             string              `json:"name"`
	RPCCount         int                 `json:"rpc_count"`
	RPCNS            int64               `json:"rpc_ns"`
	GoOriginBeforeNS int64               `json:"go_origin_before_ns"`
	QPCBefore        rustAdoptionQPCRead `json:"qpc_before"`
	QPCAfter         rustAdoptionQPCRead `json:"qpc_after"`
	GoOriginAfterNS  int64               `json:"go_origin_after_ns"`
}

type rustAdoptionGoClockProbe struct {
	Before    rustAdoptionQPCRead `json:"before"`
	GoValueNS int64               `json:"go_value_ns"`
	After     rustAdoptionQPCRead `json:"after"`
}

type rustAdoptionClockCosts struct {
	SamplesPerKind int                        `json:"samples_per_kind"`
	QPCPairs       []rustAdoptionQPCPair      `json:"qpc_pairs"`
	GoNowSince     []rustAdoptionGoClockProbe `json:"go_now_since"`
	GoOriginSince  []rustAdoptionGoClockProbe `json:"go_origin_since"`
}

type rustAdoptionClockTransitions struct {
	RequestedBudgetNS    int64                      `json:"requested_budget_ns"`
	RequestedBudgetTicks int64                      `json:"requested_budget_ticks"`
	MaxSamples           int                        `json:"max_samples"`
	RequestedPauseNS     int64                      `json:"requested_pause_ns"`
	Samples              []rustAdoptionGoClockProbe `json:"samples"`
	ObservedQPCTicks     *uint64                    `json:"observed_qpc_elapsed_ticks"`
	StopReason           string                     `json:"stop_reason"`
}

type rustAdoptionClock struct {
	counter       *windows.LazyProc
	frequency     int64
	origin        time.Time
	originBracket rustAdoptionQPCPair
	queryFailures int
}

func newRustAdoptionClock(t *testing.T) *rustAdoptionClock {
	t.Helper()
	// x/sys/windows v0.47.0 does not export QPC/QPF wrappers. Resolve both
	// system procedures before a helper is started, outside measured RPCs.
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	counter := kernel32.NewProc("QueryPerformanceCounter")
	frequency := kernel32.NewProc("QueryPerformanceFrequency")
	if err := counter.Find(); err != nil {
		t.Fatalf("resolve QPC: %v", err)
	}
	if err := frequency.Find(); err != nil {
		t.Fatalf("resolve QPF: %v", err)
	}
	var hz int64
	// Call is //go:uintptrescapes. The pointer conversion stays directly in
	// the call expression and addresses only the WinAPI int64 output buffer.
	ok, _, lastErr := frequency.Call(uintptr(unsafe.Pointer(&hz)))
	if ok == 0 || hz <= 0 {
		t.Fatalf("QPF failed or returned a nonpositive frequency: result=%d hz=%d last-error=%v", ok, hz, lastErr)
	}
	clock := &rustAdoptionClock{counter: counter, frequency: hz}
	clock.originBracket.Before = clock.read()
	clock.origin = time.Now()
	clock.originBracket.After = clock.read()
	if clock.queryFailures != 0 {
		t.Fatal("initial QPC origin bracket unavailable")
	}
	return clock
}

func (clock *rustAdoptionClock) read() rustAdoptionQPCRead {
	var ticks int64
	ok, _, lastErr := clock.counter.Call(uintptr(unsafe.Pointer(&ticks)))
	result := rustAdoptionQPCRead{Ticks: ticks, OK: ok != 0}
	// LazyProc.Call's lastErr is always non-nil, even on successful WinAPI
	// calls. BOOL, not lastErr alone, determines QPC success.
	if ok == 0 {
		clock.queryFailures++
		result.Error = fmt.Sprintf("QueryPerformanceCounter returned FALSE; last-error=%v", lastErr)
	}
	return result
}

func (clock *rustAdoptionClock) readCosts() rustAdoptionClockCosts {
	result := rustAdoptionClockCosts{SamplesPerKind: rustAdoptionClockCostSamples}
	for index := 0; index < rustAdoptionClockCostSamples; index++ {
		qpc := rustAdoptionQPCPair{Before: clock.read()}
		qpc.After = clock.read()
		result.QPCPairs = append(result.QPCPairs, qpc)

		// Empty original timer expression: these are observed enclosing
		// costs, not a guaranteed overhead bound to subtract from an RPC.
		timer := rustAdoptionGoClockProbe{Before: clock.read()}
		started := time.Now()
		timer.GoValueNS = time.Since(started).Nanoseconds()
		timer.After = clock.read()
		result.GoNowSince = append(result.GoNowSince, timer)

		origin := rustAdoptionGoClockProbe{Before: clock.read()}
		origin.GoValueNS = time.Since(clock.origin).Nanoseconds()
		origin.After = clock.read()
		result.GoOriginSince = append(result.GoOriginSince, origin)
	}
	return result
}

func (clock *rustAdoptionClock) transitions() rustAdoptionClockTransitions {
	// ceil(frequency / 20), without multiplying counts into nanoseconds.
	budgetTicks := clock.frequency / rustAdoptionClockBudgetDivisor
	if clock.frequency%rustAdoptionClockBudgetDivisor != 0 {
		budgetTicks++
	}
	result := rustAdoptionClockTransitions{
		RequestedBudgetNS:    int64(time.Second / rustAdoptionClockBudgetDivisor),
		RequestedBudgetTicks: budgetTicks,
		MaxSamples:           rustAdoptionClockTransitionSamples,
		RequestedPauseNS:     int64(rustAdoptionClockProbePause),
		StopReason:           "sample_cap",
	}
	for index := 0; index < rustAdoptionClockTransitionSamples; index++ {
		sample := rustAdoptionGoClockProbe{Before: clock.read()}
		sample.GoValueNS = time.Since(clock.origin).Nanoseconds()
		sample.After = clock.read()
		result.Samples = append(result.Samples, sample)
		result.ObservedQPCTicks = nil
		if !sample.Before.OK || !sample.After.OK {
			result.StopReason = "counter_failure"
			break
		}
		first := result.Samples[0].Before.Ticks
		previousAfter := first
		if len(result.Samples) > 1 {
			previousAfter = result.Samples[len(result.Samples)-2].After.Ticks
		}
		if sample.Before.Ticks < previousAfter || sample.After.Ticks < sample.Before.Ticks {
			result.StopReason = "counter_order_ambiguous_or_reversed"
			break
		}
		// Unsigned subtraction represents the full nonnegative distance
		// even if a valid signed QPC interval crosses zero.
		elapsedTicks := uint64(sample.After.Ticks) - uint64(first)
		result.ObservedQPCTicks = &elapsedTicks
		if elapsedTicks >= uint64(budgetTicks) {
			result.StopReason = "qpc_budget"
			break
		}
		if index+1 == rustAdoptionClockTransitionSamples {
			break
		}
		// Requested 1 ms pauses improve the chance of seeing transitions
		// without a busy wait. The QPC bound is cooperative: scheduling or
		// the last read/sleep may overshoot it; raw actual ticks are retained.
		time.Sleep(rustAdoptionClockProbePause)
	}
	return result
}
