package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/api/apitest"
	"mcp-local-hub/internal/binaryadmission"
	"mcp-local-hub/internal/gui"
	"mcp-local-hub/internal/scheduler"
)

type weeklyGUIBindingScheduler struct {
	*setupFakeScheduler
	created []scheduler.TaskSpec
}

func (s *weeklyGUIBindingScheduler) Create(spec scheduler.TaskSpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, spec)
	// Stop at the existing fake Scheduler boundary. No real task is created.
	return errNotImplementedForSetupTest
}

// The native qualification copies the existing inert V4 cohort into this
// private home and pins it before and after the test. The ordinary restart
// fixture still runs unchanged when this additional probe is not selected.
func weeklyGUIBindingProbe(t *testing.T) (windowsCanonicalEntryCommandInput, func(*gui.Server, int) error) {
	t.Helper()
	home := os.Getenv("MCPHUB_WEEKLY_GUI_TEST_HOME")
	if runtime.GOOS != "windows" || home == "" {
		return windowsCanonicalEntryCommandInput{}, nil
	}
	raw, err := os.ReadFile(filepath.Join(os.Getenv("MCPHUB_WEEKLY_INSTALLED_FIXTURE"), "snapshot.json"))
	if err != nil || binaryadmission.RuntimeDigest(raw) != os.Getenv("MCPHUB_WEEKLY_INSTALLED_FIXTURE_SHA256") {
		t.Fatalf("qualified GUI binding fixture differs: %v", err)
	}
	var snapshot struct {
		BuildID           string                                      `json:"build_id"`
		ReverseProjection string                                      `json:"reverse_projection"`
		CanonicalEntry    binaryadmission.WindowsCanonicalEntryFileV1 `json:"canonical_entry"`
	}
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	binding, err := binaryadmission.NewWindowsCanonicalEntryBuildBindingV1(snapshot.BuildID, snapshot.CanonicalEntry.SHA256, snapshot.ReverseProjection)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Cleanup(api.SetTestCanonicalMcphubPath(""))
	entry, err := api.LocalInstallMcphubPath()
	if err != nil || entry != filepath.Join(home, ".local", "bin", "mcphub.exe") {
		t.Fatalf("GUI fixture escaped its private home: %s: %v", entry, err)
	}
	localData := apitest.HardenedTempDir(t)
	state := apitest.HardenedDir(t, filepath.Join(localData, "mcp-local-hub"))
	t.Setenv("LOCALAPPDATA", localData)
	t.Setenv("XDG_DATA_HOME", localData)
	t.Cleanup(api.SetDaemonStateRootForTest(state))
	sch := &weeklyGUIBindingScheduler{setupFakeScheduler: &setupFakeScheduler{tasks: map[string][]byte{}}}
	t.Cleanup(api.InstallTestHooks(func() (api.TestSchedulerIface, error) { return sch, nil },
		func() map[string]api.TestClientIface { return nil }, filepath.Join(state, "workspaces.yaml")))
	t.Cleanup(api.SetTestSchedulerFactoryFn(func() (scheduler.Scheduler, error) { return sch, nil }))
	return windowsCanonicalEntryCommandInput{binding: binding}, func(server *gui.Server, port int) error {
		req := httptest.NewRequest(http.MethodPut, fmt.Sprintf("http://127.0.0.1:%d/api/daemons/weekly-schedule", port), strings.NewReader(`{"schedule":"weekly Tue 14:30"}`))
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		sch.mu.Lock()
		created := append([]scheduler.TaskSpec(nil), sch.created...)
		deletes, imports := len(sch.deleteCalls), len(sch.importXMLCalls)
		sch.mu.Unlock()
		if rec.Code != http.StatusInternalServerError || len(created) != 1 || deletes != 0 || imports != 0 {
			return fmt.Errorf("GUI binding did not reach the selected fake owner: status=%d creates=%d delete/import=%d/%d body=%s", rec.Code, len(created), deletes, imports, rec.Body.String())
		}
		spec := created[0]
		if spec.Command != entry || spec.WorkingDir != filepath.Dir(entry) || spec.WeeklyTrigger == nil || spec.WeeklyTrigger.DayOfWeek != 2 || spec.WeeklyTrigger.HourLocal != 14 || spec.WeeklyTrigger.MinuteLocal != 30 {
			return fmt.Errorf("GUI immutable binding lost installed command/directory or calendar: %+v", spec)
		}
		for _, rel := range []string{"mcphub.exe", "mcphub-product/mcphub.exe", "mcphub-product/windows-product-identity.json", "mcphub-product/runtime-payload.json"} {
			f, err := os.OpenFile(filepath.Join(filepath.Dir(entry), filepath.FromSlash(rel)), os.O_WRONLY, 0)
			if err != nil {
				return fmt.Errorf("GUI binding retained an original after failure: %w", err)
			}
			if err := f.Close(); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestWeeklyGUINormalCompositionKeepsImmutableBinding(t *testing.T) {
	input, probe := weeklyGUIBindingProbe(t)
	if probe == nil {
		t.Skip("the qualified existing GUI V4 fixture was not selected")
	}
	t.Setenv("MCPHUB_GUI_RESTART_V3", "0")
	gui.ResetRestartV3ResolvedForTest()
	t.Cleanup(gui.ResetRestartV3ResolvedForTest)
	s, err := composeGuiServerRestartV3(context.Background(), &cobra.Command{}, nil, 9125, "", nil, nil, restartV3ParentRuntime{}, input)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Broadcaster().Close)
	input.binding = binaryadmission.WindowsCanonicalEntryBuildBindingV1{}
	input.bindingErr = errors.New("later caller input must not replace the captured binding")
	if err := probe(s, 9125); err != nil {
		t.Fatal(err)
	}
}

func TestWeeklyRegisterBindingRefusalLeavesSupervisedModeAvailable(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows linker binding gate")
	}
	cause := errors.New("private invalid linker binding")
	for _, supervised := range []bool{false, true} {
		c := newRegisterCmdRealWithWindowsCanonicalEntryInput(windowsCanonicalEntryCommandInput{bindingErr: cause})
		// Conflicting flags stop the supervised case before any Register effect.
		args := []string{"fixture-workspace", "--weekly-refresh", "--no-weekly-refresh"}
		if supervised {
			args = append(args, "--supervised")
		}
		c.SetArgs(args)
		err := c.Execute()
		if !supervised && !errors.Is(err, cause) {
			t.Fatalf("legacy register lost its early binding refusal: %v", err)
		}
		if supervised && (errors.Is(err, cause) || err == nil || !strings.Contains(err.Error(), "cannot use both")) {
			t.Fatalf("supervised register was blocked by a persistent-task binding: %v", err)
		}
	}
}
