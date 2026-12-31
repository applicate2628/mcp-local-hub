//go:build windows && cst_vptr_probe

package process

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

type cstD1TransferOutcome struct {
	PreVendorCopyEqual   bool
	VendorHeldUntilACK   bool
	PostflightCopyHeld   bool
	LeaseSettledAfterACK bool
	StrictSettled        bool
}

// This uses the real Python AuthorizedBundleTransfer on a tiny test-owned
// bundle, but no CST import, project open, debugger, or field query.
func TestCSTD1TransferTwoACKSynthetic(t *testing.T) {
	got, err := cstD1RunTransferTwoACKSynthetic(t)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PreVendorCopyEqual || !got.VendorHeldUntilACK || !got.PostflightCopyHeld ||
		!got.LeaseSettledAfterACK || !got.StrictSettled {
		t.Fatalf("transfer/ACK custody incomplete: %+v", got)
	}
}

type cstD1TransferRequest struct {
	Version              int               `json:"version"`
	Mode                 string            `json:"mode"`
	RunNonce             string            `json:"runNonce"`
	Events               map[string]string `json:"events"`
	SourceProject        string            `json:"sourceProject"`
	WorkspaceChild       string            `json:"workspaceChild"`
	ControlRoot          string            `json:"controlRoot"`
	SourceManifestSHA256 string            `json:"sourceManifestSha256"`
	HelperSHA256         string            `json:"helperSha256"`
	TimeoutMS            int               `json:"timeoutMs"`
}

type cstD1PhaseProof struct {
	Version                 int    `json:"version"`
	Phase                   string `json:"phase"`
	RunNonce                string `json:"runNonce"`
	SourceManifestSHA256    string `json:"sourceManifestSha256"`
	CopyManifestSHA256      string `json:"copyManifestSha256"`
	RowCount                int    `json:"rowCount"`
	WorkspaceIdentitySHA256 string `json:"workspaceIdentitySha256"`
	SourcePreserved         bool   `json:"sourcePreserved,omitempty"`
	CopyAudited             bool   `json:"copyAudited,omitempty"`
	VendorClosed            bool   `json:"vendorClosed,omitempty"`
	VendorLease             string `json:"vendorLease,omitempty"`
}

func cstD1ReadExactProof(control, name string, fields ...string) (raw []byte, retErr error) {
	root, err := cstD1OpenRoot(control)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(root)) }()
	if _, err := cstD1HandleInfo(root, true); err != nil {
		return nil, err
	}
	handle, err := cstD1OpenRelative(root, name, false)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(handle)) }()
	before, err := cstD1HandleInfo(handle, false)
	if err != nil {
		return nil, err
	}
	size := int64(before.FileSizeHigh)<<32 | int64(before.FileSizeLow)
	if size <= 0 || size > 4096 {
		return nil, errors.New("D1 phase proof exceeds bound")
	}
	raw = make([]byte, size)
	var count uint32
	if err := windows.ReadFile(handle, raw, &count, nil); err != nil || int64(count) != size {
		return nil, fmt.Errorf("D1 phase proof read incomplete: %d/%d %w", count, size, err)
	}
	after, err := cstD1HandleInfo(handle, false)
	if err != nil || before.VolumeSerialNumber != after.VolumeSerialNumber || before.FileIndexHigh != after.FileIndexHigh ||
		before.FileIndexLow != after.FileIndexLow || before.FileSizeHigh != after.FileSizeHigh ||
		before.FileSizeLow != after.FileSizeLow || before.LastWriteTime != after.LastWriteTime {
		return nil, fmt.Errorf("D1 phase proof changed while read: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, errors.New("D1 phase proof is not an object")
	}
	seen := make(map[string]bool, len(fields))
	allowed := make(map[string]bool, len(fields))
	for _, field := range fields {
		allowed[field] = true
	}
	for decoder.More() {
		keyToken, err := decoder.Token()
		key, ok := keyToken.(string)
		if err != nil || !ok || !allowed[key] || seen[key] {
			return nil, fmt.Errorf("D1 phase proof duplicate/unknown key %v", keyToken)
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("D1 phase proof field %s invalid: %w", key, err)
		}
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(seen) != len(fields) {
		return nil, errors.New("D1 phase proof missing key or terminator")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("D1 phase proof trailing data")
	}
	return raw, nil
}

func cstD1WorkspaceIdentitySHA(path string) (digest string, retErr error) {
	handle, err := cstD1OpenRoot(path)
	if err != nil {
		return "", err
	}
	defer func() { retErr = errors.Join(retErr, windows.CloseHandle(handle)) }()
	info, err := cstD1HandleInfo(handle, true)
	if err != nil {
		return "", err
	}
	index := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	identity := fmt.Sprintf("%d:%d", info.VolumeSerialNumber, index)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(identity))), nil
}

func cstD1RunTransferTwoACKSynthetic(t *testing.T) (out cstD1TransferOutcome, retErr error) {
	t.Helper()
	python, err := exec.LookPath("python")
	if err != nil {
		return out, err
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		return out, err
	}
	ownedBase := filepath.Join(repoRoot, ".scratch")
	baseInfo, err := os.Lstat(ownedBase)
	if err != nil || !baseInfo.IsDir() || baseInfo.Mode()&os.ModeSymlink != 0 {
		return out, fmt.Errorf("D1 test scratch base unsafe: %w", err)
	}
	root, err := os.MkdirTemp(ownedBase, "cst-d1-two-ack-")
	if err != nil {
		return out, err
	}
	clean := false
	defer func() {
		if !clean {
			t.Logf("D1 test-owned root retained for unresolved disposition: %s", root)
		}
	}()
	defer func() {
		if clean {
			resolvedBase, baseErr := filepath.EvalSymlinks(ownedBase)
			resolvedRoot, rootErr := filepath.EvalSymlinks(root)
			if baseErr != nil || rootErr != nil || filepath.Dir(resolvedRoot) != resolvedBase {
				retErr = errors.Join(retErr, fmt.Errorf("D1 test root cleanup identity: base=%v root=%v", baseErr, rootErr))
				return
			}
			retErr = errors.Join(retErr, os.RemoveAll(root))
		}
	}()
	source := filepath.Join(root, "source")
	resultDir := filepath.Join(source, "probe", "Result")
	if err := os.MkdirAll(resultDir, 0o700); err != nil {
		return out, err
	}
	project := filepath.Join(source, "probe.cst")
	if err := os.WriteFile(project, []byte("abc"), 0o600); err != nil {
		return out, err
	}
	if err := os.WriteFile(filepath.Join(resultDir, "frame.m3d"), []byte("def"), 0o600); err != nil {
		return out, err
	}
	baseline, err := cstD1NoFollowBundle(project, false)
	if err != nil || len(baseline.Rows) != 2 {
		return out, fmt.Errorf("D1 preflight baseline: %w", err)
	}
	control := filepath.Join(root, "control")
	if err := os.Mkdir(control, 0o700); err != nil {
		return out, err
	}
	workspace := filepath.Join(control, "bundle")
	if _, err := os.Lstat(workspace); !errors.Is(err, os.ErrNotExist) {
		return out, fmt.Errorf("D1 synthetic workspace is not absent: %w", err)
	}
	fixture := filepath.Join(repoRoot, "internal", "process", "testdata", "cst_d1_two_ack_fixture.py")
	fixtureBytes, err := os.ReadFile(fixture)
	if err != nil {
		return out, err
	}
	events, err := cstD1NewTwoACKEvents()
	if err != nil {
		return out, err
	}
	defer func() { retErr = errors.Join(retErr, events.close()) }()
	request := cstD1TransferRequest{Version: 2, Mode: "synthetic", RunNonce: events.nonce, Events: events.names,
		SourceProject: project, WorkspaceChild: workspace, ControlRoot: control,
		SourceManifestSHA256: baseline.AggregateSHA256, HelperSHA256: fmt.Sprintf("%x", sha256.Sum256(fixtureBytes)), TimeoutMS: 8000}
	input, err := json.Marshal(request)
	if err != nil || len(input) > 4096 {
		return out, fmt.Errorf("D1 synthetic request bound: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.Command(python, "-B", fixture)
	cmd.Dir = repoRoot
	moduleRoot := filepath.Join(repoRoot, "servers", "electromagnetics-mcp", "src")
	cmd.Env = []string{"PYTHONPATH=" + moduleRoot, "PYTHONDONTWRITEBYTECODE=1", "PYTHONNOUSERSITE=1", "PYTHONUTF8=1"}
	for _, key := range []string{"SystemRoot", "WINDIR", "TEMP", "TMP", "COMSPEC"} {
		if value := os.Getenv(key); value != "" {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	started := make(chan cstD1RunnerStart, 1)
	finished := make(chan cstD1RunnerDone, 1)
	go func() {
		result, runErr := RunStrictlyContained(ctx, StrictRunInvocation{
			Command: cmd, Input: input, InputLimit: 4096, StdoutLimit: 8192, StderrLimit: 4096,
			started: func(job *Job, pid int) {
				select {
				case started <- cstD1RunnerStart{job: job, pid: pid}:
				default:
				}
			},
		})
		finished <- cstD1RunnerDone{result: result, err: runErr}
	}()
	var phaseErr error
	select {
	case start := <-started:
		if start.job == nil || start.pid <= 0 {
			phaseErr = errors.New("BLOCKED:strict_start_unobserved")
		}
	case <-time.After(5 * time.Second):
		phaseErr = errors.New("BLOCKED:strict_start_unobserved deadline")
	}
	const vendorMarker = "vendor-entered.json"
	var identity string
	for i, ready := range cstD1TwoACKReady {
		if phaseErr != nil {
			break
		}
		waitCtx, stopWait := context.WithTimeout(ctx, 8*time.Second)
		phaseErr = events.awaitReady(waitCtx, ready)
		stopWait()
		if phaseErr != nil {
			break
		}
		switch i {
		case 0:
			var proof cstD1PhaseProof
			var raw []byte
			raw, phaseErr = cstD1ReadExactProof(control, "pre-vendor.json", "version", "phase", "runNonce", "sourceManifestSha256", "copyManifestSha256", "rowCount", "workspaceIdentitySha256")
			if phaseErr == nil {
				phaseErr = json.Unmarshal(raw, &proof)
			}
			if phaseErr == nil {
				identity, phaseErr = cstD1WorkspaceIdentitySHA(workspace)
			}
			copyManifest, copyErr := cstD1NoFollowBundle(filepath.Join(workspace, filepath.Base(project)), true)
			sourceManifest, sourceErr := cstD1NoFollowBundle(project, false)
			if phaseErr == nil && (copyErr != nil || sourceErr != nil || !reflect.DeepEqual(sourceManifest, baseline) || !reflect.DeepEqual(copyManifest, baseline) ||
				proof.Version != 2 || proof.Phase != "preVendor" || proof.RunNonce != events.nonce ||
				proof.SourceManifestSHA256 != baseline.AggregateSHA256 || proof.CopyManifestSHA256 != baseline.AggregateSHA256 ||
				proof.RowCount != len(baseline.Rows) || proof.WorkspaceIdentitySHA256 != identity) {
				phaseErr = fmt.Errorf("BLOCKED:pre_vendor_unproved source=%v copy=%v identity=%s proof=%+v", sourceErr, copyErr, identity, proof)
			}
			out.PreVendorCopyEqual = phaseErr == nil
			if phaseErr == nil {
				if _, err := os.Lstat(filepath.Join(control, vendorMarker)); !errors.Is(err, os.ErrNotExist) {
					phaseErr = errors.Join(errors.New("D1 vendor marker must be absent before ACK"), err)
				}
			}
		case 1, 2:
			field := []string{"", "E", "H"}[i]
			var raw []byte
			raw, phaseErr = cstD1ReadExactProof(control, "stage-"+field+".json", "runNonce", "phase")
			var stage struct{ RunNonce, Phase string }
			if phaseErr == nil {
				phaseErr = json.Unmarshal(raw, &stage)
			}
			if phaseErr == nil && (stage.RunNonce != events.nonce || stage.Phase != field) {
				phaseErr = errors.New("BLOCKED:frame_or_copy_unbound synthetic stage")
			}
			if i == 1 && phaseErr == nil {
				var marker struct{ RunNonce, Phase string }
				raw, phaseErr = cstD1ReadExactProof(control, vendorMarker, "runNonce", "phase")
				if phaseErr == nil {
					phaseErr = json.Unmarshal(raw, &marker)
				}
				if phaseErr == nil && (marker.RunNonce != events.nonce || marker.Phase != "vendor") {
					phaseErr = errors.New("D1 vendor marker lacks the current run and phase binding")
				}
				out.VendorHeldUntilACK = phaseErr == nil
			}
		case 3:
			var proof cstD1PhaseProof
			var raw []byte
			raw, phaseErr = cstD1ReadExactProof(control, "postflight.json", "version", "phase", "runNonce", "sourceManifestSha256", "copyManifestSha256", "rowCount", "workspaceIdentitySha256", "sourcePreserved", "copyAudited", "vendorClosed", "vendorLease")
			if phaseErr == nil {
				phaseErr = json.Unmarshal(raw, &proof)
			}
			copyManifest, copyErr := cstD1NoFollowBundle(filepath.Join(workspace, filepath.Base(project)), true)
			sourceManifest, sourceErr := cstD1NoFollowBundle(project, false)
			currentIdentity, identityErr := cstD1WorkspaceIdentitySHA(workspace)
			if phaseErr == nil && (copyErr != nil || sourceErr != nil || identityErr != nil || !reflect.DeepEqual(sourceManifest, baseline) ||
				!reflect.DeepEqual(copyManifest, baseline) || currentIdentity != identity || proof.Version != 2 || proof.Phase != "postflight" ||
				proof.RunNonce != events.nonce || proof.SourceManifestSHA256 != baseline.AggregateSHA256 ||
				proof.CopyManifestSHA256 != baseline.AggregateSHA256 || proof.RowCount != len(baseline.Rows) ||
				proof.WorkspaceIdentitySHA256 != identity || !proof.SourcePreserved || !proof.CopyAudited || !proof.VendorClosed || proof.VendorLease != "not-created") {
				phaseErr = fmt.Errorf("BLOCKED:postflight_unproved source=%v copy=%v identity=%v proof=%+v", sourceErr, copyErr, identityErr, proof)
			}
			out.PostflightCopyHeld = phaseErr == nil
		}
		if phaseErr != nil {
			break
		}
		phaseErr = events.release(cstD1TwoACKRelease[i])
	}
	if phaseErr != nil {
		phaseErr = errors.Join(phaseErr, windows.SetEvent(events.handles["cancel"]))
		cancel()
	}
	var done cstD1RunnerDone
	select {
	case done = <-finished:
	case <-time.After(6 * time.Second):
		cancel()
		return out, errors.Join(phaseErr, errors.New("BLOCKED:observer_settlement_uncertain strict runner not joined"))
	}
	if done.result.SettledExit == nil {
		return out, errors.Join(phaseErr, fmt.Errorf("BLOCKED:observer_settlement_uncertain strict exit missing: %v", done.err))
	}
	out.StrictSettled = true
	if phaseErr != nil {
		return out, errors.Join(phaseErr, fmt.Errorf("D1 synthetic child: %v stdout=%q stderr=%q", done.err, done.result.Stdout.Prefix, done.result.Stderr.Prefix))
	}
	if done.err != nil || done.result.SettledExit.ExitCode != 0 || done.result.SettledExit.TimedOut {
		return out, fmt.Errorf("D1 synthetic transfer child failed: %v exit=%+v stdout=%q stderr=%q", done.err, done.result.SettledExit, done.result.Stdout.Prefix, done.result.Stderr.Prefix)
	}
	var terminal struct {
		Status       string `json:"status"`
		LeaseSettled bool   `json:"leaseSettled"`
	}
	if err := json.Unmarshal(done.result.Stdout.Prefix, &terminal); err != nil || terminal.Status != "PASS:synthetic_two_ack" || !terminal.LeaseSettled {
		return out, fmt.Errorf("D1 synthetic terminal receipt invalid: %+v %v", terminal, err)
	}
	if _, err := os.Lstat(workspace); !errors.Is(err, os.ErrNotExist) {
		return out, fmt.Errorf("D1 exact transfer child still present after lease settlement: %w", err)
	}
	out.LeaseSettledAfterACK = true
	clean = true
	return out, nil
}
