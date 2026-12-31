package oneapirun

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// newStatusTestServer supplies fixed runtime and setvars probes.
func newStatusTestServer(root string, vsOK bool, dllDirs []string) *OneAPIRunServer {
	return &OneAPIRunServer{
		captureVSEnv:    func(context.Context) (string, []string, bool) { return root, nil, vsOK },
		dllDirsFromRoot: func(string) []string { return dllDirs },
		runtimeDLLs:     func() (string, []string) { return root, dllDirs },
	}
}

// decodeStatusResult extracts the structured statusResult JSON from a tool
// result's TextContent, failing the test on any shape mismatch.
func decodeStatusResult(t *testing.T, result *mcp.CallToolResult) statusResult {
	t.Helper()
	if result.IsError {
		text := ""
		if len(result.Content) > 0 {
			if tc, ok := result.Content[0].(*mcp.TextContent); ok {
				text = tc.Text
			}
		}
		t.Fatalf("status tool returned IsError=true: %s", text)
	}
	if len(result.Content) == 0 {
		t.Fatal("empty Content")
	}
	tc, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] is not TextContent: %T", result.Content[0])
	}
	var res statusResult
	if err := json.Unmarshal([]byte(tc.Text), &res); err != nil {
		t.Fatalf("result is not valid statusResult JSON: %v\nbody: %s", err, tc.Text)
	}
	return res
}

// emptyStatusArgs is a no-property request body (oneapi_env_status takes no
// arguments).
func emptyStatusArgs(t *testing.T) *mcp.CallToolRequest {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{})
	return (&mockCallToolRequest{Arguments: raw}).toReal()
}

// ---------------------------------------------------------------------------
// oneapi_env_status — env_source labelling + presence + components.
// ---------------------------------------------------------------------------

func TestOneAPIEnvStatus_SetvarsSourceWhenCapturable(t *testing.T) {
	// setvars captured → env_source "setvars", oneapi_present true. Root and
	// components reported from the detection seams.
	root := `C:\Program Files (x86)\Intel\oneAPI`
	dllDirs := []string{
		root + `\mkl\latest\bin`,
		root + `\tbb\latest\bin`,
		root + `\compiler\latest\bin`,
	}
	rs := newStatusTestServer(root, true /*vsOK*/, dllDirs)

	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("oneAPIEnvStatusTool: %v", err)
	}
	res := decodeStatusResult(t, result)

	if res.EnvSource != envSourceSetvars {
		t.Errorf("env_source = %q, want %q", res.EnvSource, envSourceSetvars)
	}
	if !res.OneAPIPresent {
		t.Error("oneapi_present = false, want true when setvars capturable")
	}
	if res.Root != root {
		t.Errorf("root = %q, want %q", res.Root, root)
	}
	want := []string{"mkl", "tbb", "compiler"}
	if !reflect.DeepEqual(res.Components, want) {
		t.Errorf("components = %v, want %v", res.Components, want)
	}
}

func TestOneAPISetvarsCaptureAndFallbackStayBoundToOneRoot(t *testing.T) {
	isolateOneAPIRunTemp(t)
	capturedRoot := filepath.Join(t.TempDir(), "capture-A")
	fallbackRoot := filepath.Join(t.TempDir(), "fallback-B")
	capturedPath := filepath.Join(capturedRoot, "redist")
	capturedDLL := filepath.Join(capturedRoot, "mkl", "latest", "bin")
	fallbackDLL := filepath.Join(fallbackRoot, "tbb", "latest", "bin")
	parentPath := filepath.Join(t.TempDir(), "parent-bin")
	t.Setenv("PATH", parentPath)
	sep := pathListSeparator()

	for _, tc := range []struct {
		name           string
		captureOK      bool
		captureDirs    []string
		wantSource     string
		wantRoot       string
		wantPath       string
		wantComponents []string
	}{
		{"capture_without_enumerated_dlls", true, nil, envSourceSetvars, capturedRoot, capturedPath, nil},
		{"capture_with_same_root_dlls", true, []string{capturedDLL}, envSourceSetvars, capturedRoot, capturedDLL + sep + capturedPath, []string{"mkl"}},
		{"failed_capture_uses_fallback", false, nil, envSourceOneAPIOnly, fallbackRoot, fallbackDLL + sep + parentPath, []string{"tbb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rs := &OneAPIRunServer{
				captureVSEnv: func(context.Context) (string, []string, bool) {
					if !tc.captureOK {
						return "", nil, false
					}
					return capturedRoot, []string{"PATH=" + capturedPath}, true
				},
				dllDirsFromRoot: func(root string) []string {
					if !tc.captureOK || root != capturedRoot {
						t.Errorf("unexpected captured root lookup for %q", root)
					}
					return tc.captureDirs
				},
				runtimeDLLs: func() (string, []string) {
					if tc.captureOK {
						t.Error("runtime fallback consulted despite successful capture")
					}
					return fallbackRoot, []string{fallbackDLL}
				},
			}

			result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
			if err != nil {
				t.Fatal(err)
			}
			status := decodeStatusResult(t, result)
			if status.EnvSource != tc.wantSource || !status.OneAPIPresent || status.Root != tc.wantRoot || !reflect.DeepEqual(status.Components, tc.wantComponents) {
				t.Errorf("status=%+v, want source=%q, present, root=%q, components=%v", status, tc.wantSource, tc.wantRoot, tc.wantComponents)
			}
			env, source := rs.computeRunEnv(t.Context())
			if got := pathValueOf(t, env); source != tc.wantSource || got != tc.wantPath {
				t.Errorf("run source=%q PATH=%q, want source=%q PATH=%q", source, got, tc.wantSource, tc.wantPath)
			}
		})
	}
}

func TestOneAPIEnvStatus_OneAPIOnlyWhenSetvarsMissingButDirsPresent(t *testing.T) {
	// setvars NOT capturable, but DLL dirs found → "oneapi-only", still present.
	root := `C:\oneAPI`
	dllDirs := []string{root + `\mkl\latest\bin`}
	rs := newStatusTestServer(root, false /*vsOK*/, dllDirs)

	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("oneAPIEnvStatusTool: %v", err)
	}
	res := decodeStatusResult(t, result)

	if res.EnvSource != envSourceOneAPIOnly {
		t.Errorf("env_source = %q, want %q", res.EnvSource, envSourceOneAPIOnly)
	}
	if !res.OneAPIPresent {
		t.Error("oneapi_present = false, want true when DLL dirs present")
	}
	if want := []string{"mkl"}; !reflect.DeepEqual(res.Components, want) {
		t.Errorf("components = %v, want %v", res.Components, want)
	}
}

func TestOneAPIEnvStatus_PlainWhenNothingPresent(t *testing.T) {
	// Neither setvars nor DLL dirs nor a root → "plain", not present, no
	// components, empty root.
	rs := newStatusTestServer("" /*root*/, false /*vsOK*/, nil)

	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("oneAPIEnvStatusTool: %v", err)
	}
	res := decodeStatusResult(t, result)

	if res.EnvSource != envSourcePlain {
		t.Errorf("env_source = %q, want %q", res.EnvSource, envSourcePlain)
	}
	if res.OneAPIPresent {
		t.Error("oneapi_present = true, want false when nothing present")
	}
	if res.Root != "" {
		t.Errorf("root = %q, want empty", res.Root)
	}
	if res.Components != nil {
		t.Errorf("components = %v, want nil", res.Components)
	}
}

func TestOneAPIEnvStatus_RootReportedEvenInOneAPIOnly(t *testing.T) {
	// Operator visibility: a root detected via DetectDLLDirs is reported even when
	// setvars itself could not be captured (env_source "oneapi-only").
	root := `D:\Intel\oneAPI`
	rs := newStatusTestServer(root, false, []string{root + `\tbb\latest\bin`})

	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("oneAPIEnvStatusTool: %v", err)
	}
	res := decodeStatusResult(t, result)
	if res.Root != root {
		t.Errorf("root = %q, want %q", res.Root, root)
	}
}

func TestOneAPIEnvStatus_ComponentsOmittedWhenEmpty(t *testing.T) {
	// With a root but no DLL dirs, the JSON must omit `components` entirely
	// (omitempty) so a consumer can distinguish "no components" cleanly.
	rs := newStatusTestServer(`C:\oneAPI`, true, nil)

	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("oneAPIEnvStatusTool: %v", err)
	}
	if len(result.Content) == 0 {
		t.Fatal("empty Content")
	}
	tc := result.Content[0].(*mcp.TextContent)
	var raw map[string]any
	if err := json.Unmarshal([]byte(tc.Text), &raw); err != nil {
		t.Fatalf("bad JSON: %v", err)
	}
	if _, has := raw["components"]; has {
		t.Errorf("components key present despite no DLL dirs: %s", tc.Text)
	}
}

func TestOneAPIEnvStatus_PanicRecoveredToStructuredJSON(t *testing.T) {
	// A panic from a detection seam must be recovered into a structured,
	// non-empty statusResult JSON (never a crash / empty result).
	rs := &OneAPIRunServer{
		captureVSEnv: func(context.Context) (string, []string, bool) { return "", nil, false },
		runtimeDLLs:  func() (string, []string) { panic("simulated detect fault") },
	}
	result, err := rs.oneAPIEnvStatusTool(t.Context(), emptyStatusArgs(t))
	if err != nil {
		t.Fatalf("handler returned a Go error instead of recovering: %v", err)
	}
	if result == nil {
		t.Fatal("handler returned nil result on panic")
	}
	res := decodeStatusResult(t, result)
	if res.EnvSource != envSourcePlain {
		t.Errorf("recovered env_source = %q, want %q", res.EnvSource, envSourcePlain)
	}
	if res.OneAPIPresent {
		t.Error("recovered oneapi_present = true, want false")
	}
}

// TestRegisterTools_StatusToolRegisteredWithoutUnsafeOptIn asserts the
// read-only status probe is registered even when the unsafe run gate is OFF:
// registerTools must call registerStatusTool BEFORE its early return. A
// successful run also proves the status tool's InputSchema is well-formed
// (mcp.Server.AddTool panics on a malformed schema), so the safe consistency
// probe is always exposed on a daemon that withholds the arbitrary-command tool.
func TestRegisterTools_StatusToolRegisteredWithoutUnsafeOptIn(t *testing.T) {
	t.Setenv(enableUnsafeOneAPIRunEnv, "") // unsafe run tool withheld

	rs := newStatusTestServer(`C:\oneAPI`, true, []string{`C:\oneAPI\mkl\latest\bin`})
	rs.server = mcp.NewServer(&mcp.Implementation{Name: "oneapi-run", Version: "test"}, nil)

	// Must not panic — the status tool registers (valid schema) ahead of the
	// gate; the run tool is silently withheld because the opt-in is absent.
	registerTools(rs)
}

// ---------------------------------------------------------------------------
// envSourceFor — the shared three-way precedence owner.
// ---------------------------------------------------------------------------

func TestEnvSourceFor(t *testing.T) {
	cases := []struct {
		vs, dirs bool
		want     string
	}{
		{true, true, envSourceSetvars},     // setvars wins even with dirs
		{true, false, envSourceSetvars},    // setvars alone
		{false, true, envSourceOneAPIOnly}, // dirs only
		{false, false, envSourcePlain},     // neither
	}
	for _, c := range cases {
		if got := envSourceFor(c.vs, c.dirs); got != c.want {
			t.Errorf("envSourceFor(vs=%v, dirs=%v) = %q, want %q", c.vs, c.dirs, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// componentsFromDLLDirs / componentOf — component-name derivation.
// ---------------------------------------------------------------------------

func TestComponentsFromDLLDirs_WindowsAndPosixLayouts(t *testing.T) {
	in := []string{
		`C:\Program Files (x86)\Intel\oneAPI\mkl\latest\bin`,
		`C:\Program Files (x86)\Intel\oneAPI\tbb\latest\bin`,
		`/opt/intel/oneapi/compiler/latest/bin`,
	}
	got := componentsFromDLLDirs(in)
	want := []string{"mkl", "tbb", "compiler"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("componentsFromDLLDirs = %v, want %v", got, want)
	}
}

func TestComponentsFromDLLDirs_EmptyIsNil(t *testing.T) {
	if got := componentsFromDLLDirs(nil); got != nil {
		t.Errorf("componentsFromDLLDirs(nil) = %v, want nil", got)
	}
}

func TestComponentsFromDLLDirs_SkipsUnexpectedShape(t *testing.T) {
	// A path that does not end in "<component>/latest/bin" is skipped (no
	// guessed component) rather than emitting garbage.
	in := []string{
		`C:\oneAPI\mkl\latest\bin`, // good
		`C:\weird\path`,            // too short / no "latest" tail → skipped
		`/x/y/notlatest/bin`,       // second-to-last != "latest" → skipped
	}
	got := componentsFromDLLDirs(in)
	want := []string{"mkl"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("componentsFromDLLDirs = %v, want %v (unexpected shapes skipped)", got, want)
	}
}

func TestComponentOf(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{`C:\oneAPI\mkl\latest\bin`, "mkl"},
		{`/opt/intel/oneapi/tbb/latest/bin`, "tbb"},
		{`C:\oneAPI\compiler\LATEST\bin`, "compiler"}, // "latest" matched case-insensitively
		{`too\short`, ""},
		{`/a/b/notlatest/bin`, ""},
	}
	for _, c := range cases {
		if got := componentOf(c.in); got != c.want {
			t.Errorf("componentOf(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestComponentOf_PreservesComponentAcrossLayouts(t *testing.T) {
	for _, layout := range []struct {
		name, prefix, sep, want string
	}{
		{"windows-drive", `C:\Program Files\oneAPI\mkl`, `\`, "mkl"},
		{"windows-drive-mixed", `D:/oneAPI\Compiler`, "/", "Compiler"},
		{"windows-unc", `\\server\share\oneAPI\MKL`, `\`, "MKL"},
		{"windows-relative", `oneAPI\tbb`, `\`, "tbb"},
		{"posix", `/opt/intel/oneapi/vendor\name`, "/", `vendor\name`},
		{"posix-relative", `1:/oneapi/vendor\name`, "/", `vendor\name`},
	} {
		t.Run(layout.name, func(t *testing.T) {
			for _, latest := range []string{"latest", "LATEST"} {
				for _, bin := range []string{"bin", "BIN"} {
					dir := layout.prefix + layout.sep + latest + layout.sep + bin
					if got := componentOf(dir); got != layout.want {
						t.Errorf("componentOf(%q) = %q, want %q", dir, got, layout.want)
					}
				}
			}
		})
	}
}

func TestComponentOf_RejectsWrongBinTail(t *testing.T) {
	for _, dir := range []string{
		`C:\oneAPI\mkl\latest\lib`,
		"/opt/intel/oneapi/mkl/latest/lib",
	} {
		if got := componentOf(dir); got != "" {
			t.Errorf("componentOf(%q) = %q, want empty", dir, got)
		}
	}
}
