package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

func TestReadCodexProjectHooksUsesNativeSelectedScope(t *testing.T) {
	root := t.TempDir()
	executable := filepath.Join(root, "codex.exe")
	lookup := func(name string) (string, error) {
		if name != "codex" {
			t.Fatalf("unexpected executable lookup %q", name)
		}
		return executable, nil
	}
	row := map[string]any{
		"eventName": "sessionStart", "handlerType": "command", "command": `  synthetic command "with spaces"  `,
		"sourcePath": filepath.Join(root, "logical-profile", "hooks.json"), "source": "user",
		"currentHash": "synthetic-current-hash", "trustStatus": "trusted", "matcher": nil, "enabled": true,
	}
	second := map[string]any{}
	for key, value := range row {
		second[key] = value
	}
	second["matcher"], second["enabled"], second["trustStatus"] = "Edit|Write", false, "modified"
	response := codexProjectHookReply(t, []any{map[string]any{
		"cwd": root, "hooks": []any{row, second}, "warnings": []any{}, "errors": []any{},
	}})
	run := func(ctx context.Context, invocation process.StrictRunInvocation) (process.StrictRunResult, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > codexProviderInventoryTimeout {
			t.Fatal("Codex hook inventory did not inherit its deadline")
		}
		if invocation.Command.Dir != root || !reflect.DeepEqual(invocation.Command.Args, []string{executable, "app-server", "--listen", "stdio://"}) || invocation.Input != nil {
			t.Fatal("Codex hook inventory command escaped the fixed route or project directory")
		}
		initialize, done, err := invocation.Sequence.Advance(ctx, nil, false)
		if err != nil || done || !bytes.Contains(initialize, []byte(`"method":"initialize"`)) || bytes.Contains(initialize, []byte(`"hooks/list"`)) {
			t.Fatal("Codex hook query did not start with an isolated initialize frame")
		}
		initializeReply := []byte("{\"id\":0,\"result\":{}}\n")
		followup, done, err := invocation.Sequence.Advance(ctx, initializeReply, false)
		if err != nil || done || invocation.InputLimit != len(initialize)+len(followup) {
			t.Fatal("Codex hook inventory initialization did not complete")
		}
		decoder := json.NewDecoder(bytes.NewReader(followup))
		var initialized map[string]any
		var query struct {
			ID     int
			Method string
			Params map[string][]string
		}
		if decoder.Decode(&initialized) != nil || initialized["method"] != "initialized" || decoder.Decode(&query) != nil ||
			query.ID != 1 || query.Method != "hooks/list" || !reflect.DeepEqual(query.Params, map[string][]string{"cwds": {root}}) {
			t.Fatal("Codex hook inventory did not request exactly the selected scope")
		}
		if _, done, err := invocation.Sequence.Advance(ctx, response, false); err != nil || !done {
			t.Fatal("Codex hook inventory response was not matched")
		}
		stdout := append(initializeReply, response...)
		return process.StrictRunResult{
			Stdout: process.StrictRunCapture{Prefix: stdout, Bytes: len(stdout)}, SettledExit: &process.StrictRunSettledExit{},
		}, nil
	}
	hooks, err := readCodexProjectHooks(context.Background(), root, lookup, run)
	if err != nil {
		t.Fatal(err)
	}
	want := CodexProjectHook{
		EventName: "sessionStart", HandlerType: "command", Command: row["command"].(string), SourcePath: row["sourcePath"].(string),
		Source: "user", CurrentHash: "synthetic-current-hash", TrustStatus: "trusted", Enabled: true,
	}
	modified := want
	modified.Matcher, modified.Enabled, modified.TrustStatus = "Edit|Write", false, "modified"
	if !reflect.DeepEqual(hooks, []CodexProjectHook{want, modified}) {
		t.Fatal("native trust, enabled, matcher, or record identity changed")
	}
}

func TestCodexProjectHooksRefusesIncompleteInventory(t *testing.T) {
	root := t.TempDir()
	validScope := map[string]any{"cwd": root, "hooks": []any{}, "warnings": []any{}, "errors": []any{}}
	if hooks, err := decodeCodexProjectHooks(codexProjectHookReply(t, []any{validScope}), root); err != nil || hooks == nil || len(hooks) != 0 {
		t.Fatal("empty scoped inventory is valid")
	}
	for name, data := range map[string]any{
		"null":     nil,
		"missing":  []any{},
		"multiple": []any{validScope, validScope},
		"foreign":  []any{map[string]any{"cwd": filepath.Join(root, "other"), "hooks": []any{}, "warnings": []any{}, "errors": []any{}}},
		"failed":   []any{map[string]any{"cwd": root, "hooks": []any{}, "warnings": []any{}, "errors": []any{"synthetic private error"}}},
		"invalid":  []any{map[string]any{"cwd": root, "hooks": nil, "warnings": []any{}, "errors": []any{}}},
		"bad row":  []any{map[string]any{"cwd": root, "hooks": []any{nil}, "warnings": []any{}, "errors": []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			hooks, err := decodeCodexProjectHooks(codexProjectHookReply(t, data), root)
			if hooks != nil || err == nil || strings.Contains(err.Error(), "synthetic private error") {
				t.Fatal("invalid or incomplete inventory was accepted or exposed private content")
			}
		})
	}
	for name, suffix := range map[string]string{
		"missing enabled": `,"matcher":null}`,
		"null enabled":    `,"matcher":null,"enabled":null}`,
		"missing matcher": `,"enabled":false}`,
		"duplicate trust": `,"matcher":null,"enabled":true,"trustStatus":"trusted"}`,
	} {
		t.Run(name, func(t *testing.T) {
			encodedPath, err := json.Marshal(filepath.Join(root, "hooks.json"))
			if err != nil {
				t.Fatal(err)
			}
			record := `{"eventName":"sessionStart","handlerType":"command","command":"test","source":"user","sourcePath":` +
				string(encodedPath) + `,"currentHash":"synthetic","trustStatus":"modified"` + suffix
			if _, err := decodeCodexProjectHook(json.RawMessage(record)); err == nil {
				t.Fatal("ambiguous hook registration state accepted")
			}
		})
	}
}

func TestReadCodexProjectHooksRedactsNativeFailure(t *testing.T) {
	root := t.TempDir()
	lookup := func(string) (string, error) { return filepath.Join(root, "codex.exe"), nil }
	run := func(context.Context, process.StrictRunInvocation) (process.StrictRunResult, error) {
		return process.StrictRunResult{}, &process.StrictRunError{
			Kind: process.StrictRunExecutionFailed, Cause: errors.New("synthetic private command"),
		}
	}
	hooks, err := readCodexProjectHooks(context.Background(), root, lookup, run)
	if hooks != nil || err == nil || strings.Contains(err.Error(), "synthetic private command") {
		t.Fatal("failed native hook inventory was admitted or exposed private content")
	}
}

func codexProjectHookReply(t *testing.T, data any) []byte {
	t.Helper()
	reply, err := json.Marshal(map[string]any{"id": 1, "result": map[string]any{"data": data}})
	if err != nil {
		t.Fatal(err)
	}
	return append(reply, '\n')
}
