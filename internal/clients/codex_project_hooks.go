package clients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"mcp-local-hub/internal/process"
)

// CodexProjectHook is a registration observed by Codex for one project context.
// Command, source path, and current hash are the native values. A null matcher
// is represented by the empty string.
type CodexProjectHook struct {
	EventName   string
	HandlerType string
	Command     string
	SourcePath  string
	Source      string
	CurrentHash string
	TrustStatus string
	Matcher     string
	Enabled     bool
}

// ReadCodexProjectHooks reads current registrations through the selected
// native Codex profile. The observation does not change trust or run hooks.
func ReadCodexProjectHooks(ctx context.Context, projectRoot string) ([]CodexProjectHook, error) {
	return readCodexProjectHooks(ctx, projectRoot, exec.LookPath, process.RunStrictlyContained)
}

func readCodexProjectHooks(ctx context.Context, projectRoot string, lookup func(string) (string, error), run func(context.Context, process.StrictRunInvocation) (process.StrictRunResult, error)) ([]CodexProjectHook, error) {
	if ctx == nil || !filepath.IsAbs(projectRoot) || strings.ContainsRune(projectRoot, 0) {
		return nil, ErrProjectClientInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, codexProviderInventoryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root := filepath.Clean(projectRoot)
	sequence, err := newCodexAppServerReadSequence(root, codexNativeHooksList)
	if err != nil {
		return nil, err
	}
	exe, err := lookup("codex")
	if err != nil || !filepath.IsAbs(exe) {
		return nil, errors.New("Codex executable unavailable for hook inventory")
	}
	command, err := resolveCodexProviderCommandWithLookup(exe, lookup, codexNativeHooksList, "")
	if err != nil {
		return nil, errors.New("Codex executable route unsupported for hook inventory")
	}
	command.Dir = root
	result, err := run(ctx, process.StrictRunInvocation{
		Command: command, Sequence: sequence, InputLimit: sequence.inputLimit,
		StdoutLimit: codexProviderInventoryStdoutLimit, StderrLimit: codexProviderInventoryStderrLimit,
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		var failure *process.StrictRunError
		if errors.As(err, &failure) {
			return nil, fmt.Errorf("Codex hook inventory process failed (%s)", failure.Kind)
		}
		return nil, errors.New("Codex hook inventory process failed")
	}
	if result.SettledExit == nil || result.SettledExit.ExitCode != 0 || result.SettledExit.TimedOut ||
		result.Stdout.Truncated || result.Stdout.Bytes != len(result.Stdout.Prefix) ||
		result.Stderr.Truncated || result.Stderr.Bytes != len(result.Stderr.Prefix) {
		return nil, errors.New("Codex hook inventory process result incomplete")
	}
	if err := sequence.validateCapture(result.Stdout); err != nil {
		return nil, err
	}
	hooks, err := decodeCodexProjectHooks(sequence.response, root)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	return hooks, err
}

func decodeCodexProjectHooks(response []byte, root string) ([]CodexProjectHook, error) {
	message, err := codexConfiguredObject(response)
	if err != nil {
		return nil, errors.New("Codex hook inventory response invalid")
	}
	result, err := codexConfiguredObject(message["result"])
	if err != nil {
		return nil, errors.New("Codex hook inventory result invalid")
	}
	var scopes []json.RawMessage
	if json.Unmarshal(result["data"], &scopes) != nil || len(scopes) != 1 {
		return nil, errors.New("Codex hook inventory must return one project scope")
	}
	scope, err := codexConfiguredObject(scopes[0])
	if err != nil {
		return nil, errors.New("Codex hook inventory scope invalid")
	}
	var cwd string
	if json.Unmarshal(scope["cwd"], &cwd) != nil || !filepath.IsAbs(cwd) || strings.ContainsRune(cwd, 0) || CanonicalProjectKey(cwd) != CanonicalProjectKey(root) {
		return nil, errors.New("Codex hook inventory scope does not match project")
	}
	var scopeErrors []json.RawMessage
	if json.Unmarshal(scope["errors"], &scopeErrors) != nil || scopeErrors == nil || len(scopeErrors) != 0 {
		return nil, errors.New("Codex hook inventory scope contains errors")
	}
	var warnings []json.RawMessage
	if json.Unmarshal(scope["warnings"], &warnings) != nil || warnings == nil {
		return nil, errors.New("Codex hook inventory warnings invalid")
	}
	var records []json.RawMessage
	if json.Unmarshal(scope["hooks"], &records) != nil || records == nil {
		return nil, errors.New("Codex hook inventory records invalid")
	}
	rows := make([]CodexProjectHook, 0, len(records))
	for _, record := range records {
		hook, err := decodeCodexProjectHook(record)
		if err != nil {
			return nil, err
		}
		rows = append(rows, hook)
	}
	return rows, nil
}

func decodeCodexProjectHook(record json.RawMessage) (CodexProjectHook, error) {
	fields, err := codexConfiguredObject(record)
	if err != nil {
		return CodexProjectHook{}, errors.New("Codex hook inventory record invalid")
	}
	var hook CodexProjectHook
	for _, field := range []struct {
		key string
		dst *string
	}{
		{"eventName", &hook.EventName}, {"handlerType", &hook.HandlerType},
		{"command", &hook.Command}, {"sourcePath", &hook.SourcePath}, {"source", &hook.Source},
		{"currentHash", &hook.CurrentHash}, {"trustStatus", &hook.TrustStatus},
	} {
		if json.Unmarshal(fields[field.key], field.dst) != nil || *field.dst == "" || strings.ContainsRune(*field.dst, 0) {
			return CodexProjectHook{}, fmt.Errorf("Codex hook inventory record has invalid %s", field.key)
		}
	}
	if !filepath.IsAbs(hook.SourcePath) {
		return CodexProjectHook{}, errors.New("Codex hook inventory record source path is not absolute")
	}
	if json.Unmarshal(fields["matcher"], &hook.Matcher) != nil || strings.ContainsRune(hook.Matcher, 0) {
		return CodexProjectHook{}, errors.New("Codex hook inventory record has invalid matcher")
	}
	var enabled *bool
	if json.Unmarshal(fields["enabled"], &enabled) != nil || enabled == nil {
		return CodexProjectHook{}, errors.New("Codex hook inventory record has invalid enabled status")
	}
	hook.Enabled = *enabled
	return hook, nil
}
