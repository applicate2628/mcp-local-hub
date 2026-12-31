package clients

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// NewCodexCLI returns a Client bound to ~/.codex/config.toml.
func NewCodexCLI() (Client, error) {
	home, err := resolveCodexHome()
	if err != nil {
		return nil, err
	}
	return newLockingClient(&codexCLI{path: filepath.Join(home, "config.toml")}), nil
}

func resolveCodexHome() (string, error) {
	if configured, present := os.LookupEnv("CODEX_HOME"); present && configured != "" {
		if !filepath.IsAbs(configured) {
			return "", fmt.Errorf("CODEX_HOME must be absolute")
		}
		info, err := os.Stat(configured)
		if err != nil || !info.IsDir() {
			return "", fmt.Errorf("CODEX_HOME must name an existing directory")
		}
		return configured, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

type codexCLI struct {
	path                  string
	projectIdentitySHA256 string
	projectLogicalEntry   string
}

// CodexTransport identifies the transport fields a Codex MCP table contributes.
// It deliberately has no "mixed" success value: a table carrying both fields is
// malformed for this interoperability boundary and is refused by its caller.
type CodexTransport string

const (
	CodexTransportNone  CodexTransport = "none"
	CodexTransportHTTP  CodexTransport = "http"
	CodexTransportStdio CodexTransport = "stdio"
)

var (
	ErrCodexDesiredTransportInvalid  = errors.New("CODEX_DESIRED_TRANSPORT_INVALID")
	ErrCodexLayerRootUnresolved      = errors.New("CODEX_LAYER_ROOT_UNRESOLVED")
	ErrCodexLayerParseFailed         = errors.New("CODEX_LAYER_PARSE_FAILED")
	ErrCodexTargetNameConflict       = errors.New("CODEX_TARGET_NAME_CONFLICT")
	ErrCodexLayerCollisionUnowned    = errors.New("CODEX_LAYER_COLLISION_UNOWNED_GLOBAL")
	ErrCodexConfigReadbackFailed     = errors.New("CODEX_CLIENT_CONFIG_READBACK_FAILED")
	ErrCodexConfigRollbackIncomplete = errors.New("CODEX_CLIENT_CONFIG_ROLLBACK_INCOMPLETE")
)

// CodexTransportTarget is the planner-owned physical Codex key for one logical
// MCP name. Project layers are inspected only; filesystem paths stay private to
// the resolver and are never returned to API, CLI, GUI, or event consumers.
type CodexTransportTarget struct {
	LogicalEntryName    string
	TargetEntryName     string
	CrossLayerCollision bool
	// ExistingExactTarget reports only a read-time classification: the resolved
	// alias is already the exact desired hub HTTP entry. It grants no write
	// authority; the caller must independently validate its source and plan.
	ExistingExactTarget bool
	ProjectLayerPresent bool
}

// CodexTransportTargetRequest carries the composition-root authority used for
// read-only project-layer discovery. No transaction reads the process working
// directory; callers must explicitly supply both bounded paths.
type CodexTransportTargetRequest struct {
	LogicalEntryName string
	// DesiredTransport is the transport the caller plans to write. It is
	// intentionally distinct from an observed global table: every applicable
	// layer is compared against this target, including when the global config
	// or its same-name table is absent.
	DesiredTransport CodexTransport
	// DesiredEntry is the typed hub entry shape used only to classify an
	// existing alias as exact. It does not authorize mutation.
	DesiredEntry MCPEntry
	ProjectRoot  string
	WorkingDir   string
}

type CodexHTTPRelocationOutcome string

const (
	CodexHTTPRelocationCommitted         CodexHTTPRelocationOutcome = "committed"
	CodexHTTPRelocationAlreadyConfigured CodexHTTPRelocationOutcome = "already-configured"
)

type CodexHTTPRelocationResult struct {
	LogicalSource    string
	TargetEntry      string
	WriteTarget      string
	DesiredTransport CodexTransport
	CollisionReason  string
	Action           string
	Outcome          CodexHTTPRelocationOutcome
	SourceSnapshot   map[string]any
	Readback         CodexHTTPRelocationReadback
	exactInverse     *codexHTTPInverseCapsule
}

// CodexManagedActivationProof is the private-data-free observation of policy
// preserved by one committed global relocation. Its zero value proves nothing.
type CodexManagedActivationProof struct {
	binding       ManagedRegistrationFingerprint
	appliedConfig ManagedRegistrationFingerprint
	disabled      bool
}

func codexManagedActivationBinding(path, source, target string, transport CodexTransport, entry MCPEntry) ManagedRegistrationFingerprint {
	return managedRegistrationDomainSHA256("codex-relocation-activation/v1",
		path, source, target, string(transport), entry.Name, entry.URL, strconv.Itoa(entry.ToolTimeoutSec))
}

// ManagedActivationProof derives the expected state from the locked original
// bytes, and checks it against the exact bytes verified by relocation.
func (result CodexHTTPRelocationResult) ManagedActivationProof() (CodexManagedActivationProof, error) {
	capsule := result.exactInverse
	fail := func() (CodexManagedActivationProof, error) {
		return CodexManagedActivationProof{}, ErrCodexConfigReadbackFailed
	}
	if capsule == nil || capsule.source == capsule.target || capsule.entry.Name != capsule.target ||
		len(capsule.entry.Headers) != 0 || capsule.configPath == "" {
		return fail()
	}
	before, err := decodeCodexTOMLBytes(capsule.before)
	if err != nil {
		return fail()
	}
	after, err := decodeCodexTOMLBytes(capsule.applied)
	if err != nil {
		return fail()
	}
	originalServers, _ := before["mcp_servers"].(map[string]any)
	appliedServers, _ := after["mcp_servers"].(map[string]any)
	original, exists := originalServers[capsule.source].(map[string]any)
	applied, appliedExists := appliedServers[capsule.target].(map[string]any)
	policy := managedRegistrationEnabledState(original, exists)
	transport, _, transportErr := codexTransportOfEntry(original, capsule.source)
	if transportErr != nil || (policy != ManagedRegistrationEnabled && policy != ManagedRegistrationDisabled) ||
		managedRegistrationEnabledState(applied, appliedExists) != policy {
		return fail()
	}
	return CodexManagedActivationProof{
		binding:       codexManagedActivationBinding(capsule.configPath, capsule.source, capsule.target, transport, capsule.entry),
		appliedConfig: managedRegistrationBytesSHA256(capsule.applied),
		disabled:      policy == ManagedRegistrationDisabled,
	}, nil
}

// Match binds the policy and exact applied config identity to the frozen
// operation without disclosing the config path or the original raw settings.
func (proof CodexManagedActivationProof) Match(path, source, target string, transport CodexTransport, entry MCPEntry) (disabled bool, appliedConfig ManagedRegistrationFingerprint, ok bool) {
	if proof.binding.String() == "" || proof.appliedConfig.String() == "" || len(entry.Headers) != 0 ||
		proof.binding != codexManagedActivationBinding(path, source, target, transport, entry) {
		return false, ManagedRegistrationFingerprint{}, false
	}
	return proof.disabled, proof.appliedConfig, true
}

type codexHTTPInverseCapsule struct {
	configPath, source, target string
	entry                      MCPEntry
	before, applied            []byte
}

// ExactInverse returns a cloned, transient byte-bound inverse. Its private
// preimage cannot be reconstructed from or serialized with SourceSnapshot.
func (result CodexHTTPRelocationResult) ExactInverse() *CodexHTTPInverseRelocation {
	if result.exactInverse == nil {
		return nil
	}
	capsule := cloneCodexHTTPInverseCapsule(result.exactInverse)
	document, err := decodeCodexTOMLBytes(capsule.before)
	if err != nil {
		return nil
	}
	servers, _ := document["mcp_servers"].(map[string]any)
	snapshot, _ := servers[capsule.source].(map[string]any)
	target := capsule.entry
	target.Headers = make(map[string]string, len(capsule.entry.Headers))
	for key, value := range capsule.entry.Headers {
		target.Headers[key] = value
	}
	return &CodexHTTPInverseRelocation{
		SourceEntryName: capsule.source, TargetEntryName: capsule.target,
		Target: target, SourceSnapshot: cloneCodexRawEntry(snapshot), exactInverse: capsule,
	}
}

func cloneCodexHTTPInverseCapsule(capsule *codexHTTPInverseCapsule) *codexHTTPInverseCapsule {
	cloned := *capsule
	cloned.before = append([]byte(nil), capsule.before...)
	cloned.applied = append([]byte(nil), capsule.applied...)
	cloned.entry.Headers = make(map[string]string, len(capsule.entry.Headers))
	for key, value := range capsule.entry.Headers {
		cloned.entry.Headers[key] = value
	}
	return &cloned
}

// CodexHTTPRelocationReadback is the closed receiving-state observation owned
// by the locked Codex transaction. A successful relocation result is not
// constructible without Exact.
type CodexHTTPRelocationReadback string

const CodexHTTPRelocationReadbackExact CodexHTTPRelocationReadback = "exact"

// CodexHTTPRelocation is the one-file mutation request accepted by the Codex
// adapter. The caller must have already authorized the old table through its
// captured source/provenance ownership. This type intentionally contains no
// config path: the adapter binding alone owns whether the fixed target is the
// global config or one validated project config.
type CodexHTTPRelocation struct {
	SourceEntryName string
	TargetEntryName string
	Entry           MCPEntry
	ExpectedSource  CodexTransport
	// ExpectedConfigSHA256 is mandatory for project-bound adapters and must
	// match the full config bytes observed inside the config lock immediately
	// before mutation. Global adapters preserve their existing behavior when it
	// is empty.
	ExpectedConfigSHA256 string
	// SourceSnapshot is required on a source-absent repeat. It is the exact
	// source table returned by the first committed transaction and later pinned
	// by provenance; a target shape alone never authorizes repeat ownership.
	SourceSnapshot map[string]any
	// WriteConfig is a test-only scoped writer seam. Production leaves it nil,
	// which routes through the ordinary secure config writer.
	WriteConfig WriteConfigFileFunc
}

type CodexHTTPInverseOutcome string

const (
	CodexHTTPInverseRestored        CodexHTTPInverseOutcome = "restored"
	CodexHTTPInverseAlreadyRestored CodexHTTPInverseOutcome = "already-restored"
)

type CodexHTTPInverseResult struct{ Outcome CodexHTTPInverseOutcome }

// CodexHTTPInverseRelocation is the provenance-driven inverse of one distinct
// target relocation. SourceSnapshot is the validated pre-relocation GLOBAL
// table captured by the caller; project layers never participate in this write.
type CodexHTTPInverseRelocation struct {
	SourceEntryName string
	TargetEntryName string
	Target          MCPEntry
	SourceSnapshot  map[string]any
	WriteConfig     WriteConfigFileFunc
	exactInverse    *codexHTTPInverseCapsule
}

func (c *codexCLI) Name() string       { return "codex-cli" }
func (c *codexCLI) ConfigPath() string { return c.path }

// ResolveTransportTarget returns the deterministic physical table key required
// when an applicable project layer contributes the opposite transport under the
// logical id. The root-to-working-directory chain is supplied by the composition
// root and is never inferred by walking outside root.
func (c *codexCLI) ResolveTransportTarget(req CodexTransportTargetRequest) (CodexTransportTarget, error) {
	result := CodexTransportTarget{LogicalEntryName: req.LogicalEntryName, TargetEntryName: req.LogicalEntryName}
	projectPaths, err := req.boundedProjectLayerPaths(true)
	if err != nil {
		return result, err
	}
	globalTransport, globalPresent, err := codexTransportAtOptional(c.path, req.LogicalEntryName)
	if err != nil {
		return result, err
	}
	if globalPresent && codexOppositeTransport(req.DesiredTransport, globalTransport) {
		result.CrossLayerCollision = true
	}
	for _, projectPath := range projectPaths {
		transport, present, readErr := codexTransportAtOptional(projectPath, req.LogicalEntryName)
		if readErr != nil {
			return result, readErr
		}
		if present {
			result.ProjectLayerPresent = true
			if codexOppositeTransport(req.DesiredTransport, transport) {
				result.CrossLayerCollision = true
			}
		}
	}
	if result.CrossLayerCollision {
		result.TargetEntryName = req.LogicalEntryName + "-mcphub"
		present, exact, err := codexExactDesiredHubEntryAt(c.path, result.TargetEntryName, req.DesiredEntry)
		if err != nil {
			return result, err
		} else if present && !exact {
			return result, fmt.Errorf("%w: global target %q already exists", ErrCodexTargetNameConflict, result.TargetEntryName)
		}
		result.ExistingExactTarget = present && exact
		for _, projectPath := range projectPaths {
			present, exact, err := codexExactDesiredHubEntryAt(projectPath, result.TargetEntryName, req.DesiredEntry)
			if err != nil {
				return result, err
			} else if present && !exact {
				return result, fmt.Errorf("%w: project target %q already exists", ErrCodexTargetNameConflict, result.TargetEntryName)
			}
			result.ExistingExactTarget = result.ExistingExactTarget || (present && exact)
		}
	}
	return result, nil
}

// boundedProjectLayerPaths is the shared root-to-working-directory boundary
// for Codex transport discovery. It never searches parent directories.
func (req CodexTransportTargetRequest) boundedProjectLayerPaths(legacyRootProbe bool) ([]string, error) {
	if req.LogicalEntryName == "" {
		return nil, fmt.Errorf("%w: logical entry name is empty", ErrCodexLayerRootUnresolved)
	}
	if req.DesiredTransport != CodexTransportHTTP && req.DesiredTransport != CodexTransportStdio {
		return nil, fmt.Errorf("%w: desired transport %q is invalid", ErrCodexDesiredTransportInvalid, req.DesiredTransport)
	}
	rootAbs, err := filepath.Abs(req.ProjectRoot)
	if err != nil || req.ProjectRoot == "" {
		return nil, fmt.Errorf("%w: resolve project root", ErrCodexLayerRootUnresolved)
	}
	if legacyRootProbe {
		if info, statErr := os.Stat(rootAbs); statErr != nil || !info.IsDir() {
			return nil, fmt.Errorf("%w: project root is not a directory", ErrCodexLayerRootUnresolved)
		}
	}
	workingAbs, err := filepath.Abs(req.WorkingDir)
	if err != nil || req.WorkingDir == "" {
		return nil, fmt.Errorf("%w: resolve working directory", ErrCodexLayerRootUnresolved)
	}
	rel, err := filepath.Rel(rootAbs, workingAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("%w: working directory is outside project root", ErrCodexLayerRootUnresolved)
	}
	if !legacyRootProbe {
		if _, _, err := splitCodexConfigAbsolutePath(filepath.Join(workingAbs, ".codex", "config.toml")); err != nil {
			return nil, err
		}
	}
	projectPaths := []string{filepath.Join(rootAbs, ".codex", "config.toml")}
	if rel != "." {
		current := rootAbs
		for _, part := range strings.Split(rel, string(filepath.Separator)) {
			if part == "" || part == "." {
				continue
			}
			current = filepath.Join(current, part)
			projectPaths = append(projectPaths, filepath.Join(current, ".codex", "config.toml"))
		}
	}
	return projectPaths, nil
}

// CodexHTTPAliasProjectObservation is data, not reuse or write authority.
type CodexHTTPAliasProjectObservation struct {
	LogicalHTTPPresent   bool
	LogicalStdioPresent  bool
	PhysicalAliasPresent bool
}

// CodexHTTPAliasProjectClassifier consumes each selected layer once while the
// composition owns its native read scope. It retains no bytes or handles.
type CodexHTTPAliasProjectClassifier func(read func(int) ([]byte, bool, error)) (CodexHTTPAliasProjectObservation, error)

// WithCodexHTTPAliasProjectLayers enumerates only the declared boundary. The
// private composition must qualify it physically, invoke classify within that
// scope, and report any read or settlement failure. No legacy reader fallback.
func WithCodexHTTPAliasProjectLayers(ctx context.Context, logical, projectRoot, workingDir string, scope func(context.Context, string, string, []string, CodexHTTPAliasProjectClassifier) error) error {
	if ctx == nil || scope == nil ||
		!filepath.IsAbs(projectRoot) || filepath.Clean(projectRoot) != projectRoot ||
		!filepath.IsAbs(workingDir) || filepath.Clean(workingDir) != workingDir {
		return ErrCodexLayerRootUnresolved
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	req := CodexTransportTargetRequest{
		LogicalEntryName: logical,
		DesiredTransport: CodexTransportHTTP,
		ProjectRoot:      projectRoot,
		WorkingDir:       workingDir,
	}
	paths, err := req.boundedProjectLayerPaths(false)
	if err != nil {
		return err
	}
	return scope(ctx, projectRoot, workingDir, paths, func(read func(int) ([]byte, bool, error)) (CodexHTTPAliasProjectObservation, error) {
		return observeCodexHTTPAliasProjectLayers(logical, len(paths), read)
	})
}

// Both names in a layer are tested in one TOML decode. No partial facts.
func observeCodexHTTPAliasProjectLayers(logical string, count int, read func(int) ([]byte, bool, error)) (CodexHTTPAliasProjectObservation, error) {
	var observed CodexHTTPAliasProjectObservation
	for i := 0; i < count; i++ {
		data, present, err := read(i)
		if err != nil {
			return CodexHTTPAliasProjectObservation{}, err
		}
		if !present {
			continue
		}
		servers, err := codexLayerServersFromBytes(data)
		if err != nil {
			return CodexHTTPAliasProjectObservation{}, err
		}
		logicalEntry, present, err := codexRawLayerEntry(servers, logical)
		if err != nil {
			return CodexHTTPAliasProjectObservation{}, err
		}
		if present {
			transport, _, err := codexTransportOfEntry(logicalEntry, logical)
			if err != nil {
				return CodexHTTPAliasProjectObservation{}, err
			}
			observed.LogicalHTTPPresent = observed.LogicalHTTPPresent || transport == CodexTransportHTTP
			observed.LogicalStdioPresent = observed.LogicalStdioPresent || transport == CodexTransportStdio
		}
		_, present, err = codexRawLayerEntry(servers, logical+"-mcphub")
		if err != nil {
			return CodexHTTPAliasProjectObservation{}, err
		}
		observed.PhysicalAliasPresent = observed.PhysicalAliasPresent || present
	}
	return observed, nil
}

func codexOppositeTransport(left, right CodexTransport) bool {
	return (left == CodexTransportHTTP && right == CodexTransportStdio) ||
		(left == CodexTransportStdio && right == CodexTransportHTTP)
}

func codexTransportAtOptional(path, name string) (CodexTransport, bool, error) {
	raw, present, err := codexRawEntryAtOptional(path, name)
	if err != nil || !present {
		return CodexTransportNone, false, err
	}
	return codexTransportOfEntry(raw, name)
}

func codexTransportOfEntry(raw map[string]any, name string) (CodexTransport, bool, error) {
	url, hasURL := raw["url"]
	command, hasCommand := raw["command"]
	switch {
	case hasURL && hasCommand:
		return CodexTransportNone, true, fmt.Errorf("%w: transport_mixed", ErrCodexLayerParseFailed)
	case hasURL:
		if value, ok := url.(string); !ok || value == "" {
			return CodexTransportNone, true, fmt.Errorf("%w: transport_type_invalid", ErrCodexLayerParseFailed)
		}
		return CodexTransportHTTP, true, nil
	case hasCommand:
		if value, ok := command.(string); !ok || value == "" {
			return CodexTransportNone, true, fmt.Errorf("%w: transport_type_invalid", ErrCodexLayerParseFailed)
		}
		return CodexTransportStdio, true, nil
	default:
		return CodexTransportNone, true, fmt.Errorf("%w: transport_missing", ErrCodexLayerParseFailed)
	}
}

func codexExactDesiredHubEntryAt(path, name string, desired MCPEntry) (present bool, exact bool, err error) {
	raw, present, err := codexRawEntryAtOptional(path, name)
	if err != nil || !present {
		return present, false, err
	}
	exact, err = codexHubEntryMatches(raw, desired)
	return true, exact, err
}

func codexRawEntryAtOptional(path, name string) (map[string]any, bool, error) {
	servers, err := codexLayerServersAtOptional(path)
	if err != nil {
		return nil, false, err
	}
	return codexRawLayerEntry(servers, name)
}

func codexLayerServersAtOptional(path string) (map[string]any, error) {
	data, present, err := readCodexConfigNoReparse(path)
	if err != nil || !present {
		return nil, err
	}
	return codexLayerServersFromBytes(data)
}

func codexLayerServersFromBytes(data []byte) (map[string]any, error) {
	doc, err := decodeCodexTOMLBytes(data)
	if err != nil {
		return nil, err
	}
	serversValue, present := doc["mcp_servers"]
	if !present {
		return nil, nil
	}
	servers, ok := serversValue.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: container_type_invalid", ErrCodexLayerParseFailed)
	}
	return servers, nil
}

func codexRawLayerEntry(servers map[string]any, name string) (map[string]any, bool, error) {
	rawValue, present := servers[name]
	if !present {
		return nil, false, nil
	}
	raw, ok := rawValue.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("%w: entry_type_invalid", ErrCodexLayerParseFailed)
	}
	return raw, true, nil
}

// CodexConfigMaxPathComponents bounds both legacy paths and native project observations.
const CodexConfigMaxPathComponents = 256

type codexConfigPathComponent struct {
	path string
	info os.FileInfo
}

// readCodexConfigNoReparse is the single read owner for Codex layer discovery.
// It rejects links/reparse points at every existing path component, retains the
// leaf identity across open, and rechecks the component identities after open so
// a path substitution cannot silently supply bytes from another file. Missing
// components retain the documented optional-project-config behavior.
// The optional operation-local I/O port lets fixtures report read/close failures
// on this same opened file. Production calls use io.ReadAll and File.Close.
type codexConfigReadIO struct {
	read  func(*os.File) ([]byte, error)
	close func(*os.File) error
}

func readCodexConfigNoReparse(path string, injected ...codexConfigReadIO) (data []byte, present bool, resultErr error) {
	readFile := func(file *os.File) ([]byte, error) { return io.ReadAll(file) }
	closeFile := (*os.File).Close
	if len(injected) > 1 {
		return nil, false, ErrCodexLayerParseFailed
	}
	if len(injected) == 1 {
		if injected[0].read == nil || injected[0].close == nil {
			return nil, false, ErrCodexLayerParseFailed
		}
		readFile, closeFile = injected[0].read, injected[0].close
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, false, fmt.Errorf("%w: resolve Codex config path", ErrCodexLayerParseFailed)
	}
	root, parts, err := splitCodexConfigAbsolutePath(absPath)
	if err != nil {
		return nil, false, err
	}

	components := make([]codexConfigPathComponent, 0, len(parts)+1)
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, false, fmt.Errorf("%w: inspect Codex config root", ErrCodexLayerParseFailed)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, false, fmt.Errorf("%w: Codex config root is not a real directory", ErrCodexLayerParseFailed)
	}
	components = append(components, codexConfigPathComponent{path: root, info: rootInfo})

	current := root
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if os.IsNotExist(statErr) {
			return nil, false, nil
		}
		if statErr != nil {
			return nil, false, fmt.Errorf("%w: inspect Codex config component", ErrCodexLayerParseFailed)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, false, fmt.Errorf("%w: Codex config path contains a link or reparse point", ErrCodexLayerParseFailed)
		}
		leaf := index == len(parts)-1
		if leaf {
			if !info.Mode().IsRegular() {
				return nil, false, fmt.Errorf("%w: Codex config is not a regular file", ErrCodexLayerParseFailed)
			}
		} else if !info.IsDir() {
			return nil, false, fmt.Errorf("%w: Codex config path ancestor is not a directory", ErrCodexLayerParseFailed)
		}
		components = append(components, codexConfigPathComponent{path: current, info: info})
	}

	file, err := os.Open(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("%w: open Codex config", ErrCodexLayerParseFailed)
	}
	defer func() {
		if closeErr := closeFile(file); closeErr != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("%w: close Codex config: %w", ErrCodexLayerParseFailed, closeErr))
		}
	}()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || len(components) == 0 || !os.SameFile(components[len(components)-1].info, openedInfo) {
		return nil, false, fmt.Errorf("%w: Codex config identity changed during open", ErrCodexLayerParseFailed)
	}
	if err := recheckCodexConfigPathComponents(components); err != nil {
		return nil, false, err
	}
	data, err = readFile(file)
	if err != nil {
		return nil, false, fmt.Errorf("%w: read Codex config: %w", ErrCodexLayerParseFailed, err)
	}
	return data, true, nil
}

func splitCodexConfigAbsolutePath(path string) (string, []string, error) {
	clean := filepath.Clean(path)
	volume := filepath.VolumeName(clean)
	rest := strings.TrimPrefix(clean, volume)
	separator := string(filepath.Separator)
	if !strings.HasPrefix(rest, separator) {
		return "", nil, fmt.Errorf("%w: Codex config path is not absolute", ErrCodexLayerParseFailed)
	}
	root := volume + separator
	rest = strings.TrimPrefix(rest, separator)
	if rest == "" {
		return "", nil, fmt.Errorf("%w: Codex config path has no file component", ErrCodexLayerParseFailed)
	}
	parts := strings.Split(rest, separator)
	if len(parts) > CodexConfigMaxPathComponents {
		return "", nil, fmt.Errorf("%w: Codex config path has too many components", ErrCodexLayerParseFailed)
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", nil, fmt.Errorf("%w: Codex config path contains an invalid component", ErrCodexLayerParseFailed)
		}
	}
	return root, parts, nil
}

func recheckCodexConfigPathComponents(components []codexConfigPathComponent) error {
	for _, component := range components {
		info, err := os.Lstat(component.path)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !os.SameFile(component.info, info) {
			return fmt.Errorf("%w: Codex config path changed during open", ErrCodexLayerParseFailed)
		}
	}
	return nil
}

// RelocateHTTPEntry replaces or relocates one approved table in this adapter's
// bound config. A global adapter retains alias relocation; a project adapter
// permits only its constructor-bound logical name as a same-name replacement.
// The caller normally reaches this through lockingClient; keeping the body here
// lets the lock owner execute precisely one read-modify-write transaction.
func (c *codexCLI) RelocateHTTPEntry(req CodexHTTPRelocation) (CodexHTTPRelocationResult, error) {
	var result CodexHTTPRelocationResult
	if req.SourceEntryName == "" || req.TargetEntryName == "" || req.Entry.URL == "" {
		return result, fmt.Errorf("%w: relocation requires source, target, and URL", ErrCodexLayerCollisionUnowned)
	}
	projectBound := c.isProjectBound()
	if projectBound {
		if req.SourceEntryName != c.projectLogicalEntry || req.SourceEntryName != req.TargetEntryName || req.Entry.Name != req.TargetEntryName {
			return result, fmt.Errorf("%w: project relocation requires one same-name source and target", ErrCodexLayerCollisionUnowned)
		}
		if req.ExpectedConfigSHA256 == "" {
			return result, fmt.Errorf("%w: expected project config fingerprint is required", ErrCodexProjectSourceChanged)
		}
	}
	originalBytes, err := c.readRelocationConfigBytes()
	if err != nil {
		if projectBound {
			return result, err
		}
		return result, fmt.Errorf("%w: read global snapshot: %v", ErrCodexLayerCollisionUnowned, err)
	}
	if projectBound {
		actualFingerprint := fmt.Sprintf("%x", sha256.Sum256(originalBytes))
		if actualFingerprint != req.ExpectedConfigSHA256 {
			return result, fmt.Errorf("%w: project config fingerprint differs", ErrCodexProjectSourceChanged)
		}
	}
	before, err := decodeCodexTOMLBytes(originalBytes)
	if err != nil {
		return result, err
	}
	expected := cloneCodexDocument(before)
	servers, ok := expected["mcp_servers"].(map[string]any)
	if !ok {
		return result, fmt.Errorf("%w: source global table %q is absent", ErrCodexLayerCollisionUnowned, req.SourceEntryName)
	}
	rawValue, sourcePresent := servers[req.SourceEntryName]
	raw, exists := rawValue.(map[string]any)
	if sourcePresent && !exists {
		return result, fmt.Errorf("%w: entry_type_invalid", ErrCodexLayerParseFailed)
	}
	if !exists && req.TargetEntryName != req.SourceEntryName {
		targetValue, targetPresent := servers[req.TargetEntryName]
		target, targetExists := targetValue.(map[string]any)
		if targetPresent && !targetExists {
			return result, fmt.Errorf("%w: entry_type_invalid", ErrCodexLayerParseFailed)
		}
		if targetExists {
			matches, matchErr := codexSourceProvenHTTPMatches(target, req.SourceSnapshot, req.Entry)
			if matchErr != nil {
				return result, matchErr
			}
			if len(req.SourceSnapshot) != 0 && matches {
				return c.codexRelocationResult(req, CodexHTTPRelocationAlreadyConfigured, nil), nil
			}
			if len(req.SourceSnapshot) == 0 {
				return result, fmt.Errorf("%w: target global table %q has no caller-proven source snapshot", ErrCodexLayerCollisionUnowned, req.TargetEntryName)
			}
			return result, fmt.Errorf("%w: target global table %q is not the expected owned hub entry", ErrCodexTargetNameConflict, req.TargetEntryName)
		}
		return result, fmt.Errorf("%w: source global table %q is absent", ErrCodexLayerCollisionUnowned, req.SourceEntryName)
	}
	if !exists {
		return result, fmt.Errorf("%w: source %s table %q is absent or malformed", ErrCodexLayerCollisionUnowned, c.codexConfigScope(), req.SourceEntryName)
	}
	if req.SourceEntryName == req.TargetEntryName && len(req.SourceSnapshot) != 0 {
		matches, matchErr := codexSourceProvenHTTPMatches(raw, req.SourceSnapshot, req.Entry)
		if matchErr != nil {
			return result, matchErr
		}
		if matches {
			return c.codexRelocationResult(req, CodexHTTPRelocationAlreadyConfigured, nil), nil
		}
	}
	actual, _, classifyErr := codexTransportOfEntry(raw, req.SourceEntryName)
	if classifyErr != nil {
		return result, classifyErr
	}
	if actual != req.ExpectedSource {
		return result, fmt.Errorf("%w: source %s table %q transport is %s, expected %s", ErrCodexLayerCollisionUnowned, c.codexConfigScope(), req.SourceEntryName, actual, req.ExpectedSource)
	}
	sourceSnapshot := cloneCodexRawEntry(raw)
	if req.TargetEntryName != req.SourceEntryName {
		if targetValue, targetPresent := servers[req.TargetEntryName]; targetPresent {
			target, targetIsTable := targetValue.(map[string]any)
			if !targetIsTable {
				return result, fmt.Errorf("%w: entry_type_invalid", ErrCodexLayerParseFailed)
			}
			if _, matchErr := codexHubEntryMatches(target, req.Entry); matchErr != nil {
				return result, matchErr
			}
			return result, fmt.Errorf("%w: target global table %q already exists", ErrCodexTargetNameConflict, req.TargetEntryName)
		}
		delete(servers, req.SourceEntryName)
	}
	servers[req.TargetEntryName] = codexHTTPReplacement(raw, req.Entry)
	expected["mcp_servers"] = servers
	appliedBytes, err := replaceCodexTransportBytes(originalBytes, req.SourceEntryName, req.TargetEntryName, req.Entry)
	if err != nil {
		return result, err
	}
	if err := writeConfigFileWith(req.WriteConfig, c.path, appliedBytes); err != nil {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("CODEX_CLIENT_CONFIG_WRITE_FAILED: %w", err))
	}
	readback, err := c.readRelocationTOML()
	if err != nil {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("%w: %v", ErrCodexConfigReadbackFailed, err))
	}
	if !reflect.DeepEqual(readback, expected) {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("%w: semantic readback differs", ErrCodexConfigReadbackFailed))
	}
	actualBytes, err := c.readRelocationConfigBytes()
	if err != nil || !bytes.Equal(actualBytes, appliedBytes) {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("%w: byte readback differs", ErrCodexConfigReadbackFailed))
	}
	result = c.codexRelocationResult(req, CodexHTTPRelocationCommitted, sourceSnapshot)
	result.exactInverse = cloneCodexHTTPInverseCapsule(&codexHTTPInverseCapsule{
		configPath: c.path, source: req.SourceEntryName, target: req.TargetEntryName,
		entry: req.Entry, before: originalBytes, applied: appliedBytes,
	})
	return result, nil
}

// These are transport-owned keys, not a whitelist of valid entry settings.
// Every other existing key, including unknown policy, remains unchanged.
func codexHTTPTransportField(key string) bool {
	switch key {
	case "bearer_token_env_var", "env_http_headers", "http_headers_helper":
		return true
	default:
		return codexTransportField(key)
	}
}

// Shared stdio and older HTTP inverse proofs use this original field set.
func codexTransportField(key string) bool {
	switch key {
	case "command", "args", "env", "cwd", "env_vars", "url", "http_headers":
		return true
	default:
		return false
	}
}

func codexHTTPTransportFields(entry MCPEntry) map[string]any {
	fields := map[string]any{"url": entry.URL}
	if len(entry.Headers) > 0 {
		fields["http_headers"] = codexDecodedHeaderMap(entry.Headers)
	}
	return fields
}

func codexHTTPReplacement(source map[string]any, entry MCPEntry) map[string]any {
	return codexReplacedTransport(source, codexHTTPTransportFields(entry), codexHTTPTransportField)
}

func codexReplacedTransport(source, transport map[string]any, ownsField func(string) bool) map[string]any {
	fields := cloneCodexRawEntry(source)
	if fields == nil {
		fields = map[string]any{}
	}
	for key := range fields {
		if ownsField(key) {
			delete(fields, key)
		}
	}
	for key, value := range transport {
		fields[key] = value
	}
	return fields
}

func codexSourceProvenHTTPMatches(raw, source map[string]any, entry MCPEntry) (bool, error) {
	if len(source) == 0 {
		return codexHubEntryMatches(raw, entry)
	}
	if _, _, err := codexTransportOfEntry(source, entry.Name); err != nil {
		return false, err
	}
	if _, _, err := codexTransportOfEntry(raw, entry.Name); err != nil {
		return false, err
	}
	return reflect.DeepEqual(raw, codexHTTPReplacement(source, entry)), nil
}

func (c *codexCLI) readRelocationConfigBytes() ([]byte, error) {
	if !c.isProjectBound() {
		return os.ReadFile(c.path)
	}
	return c.readProjectConfigBytes()
}

// readProjectConfigBytes is the single physical read owner for a project-bound
// Codex adapter. It returns only bytes read through the no-link/no-reparse path
// walk; callers must not follow it with an os.ReadFile of c.path.
func (c *codexCLI) readProjectConfigBytes() ([]byte, error) {
	data, present, err := readCodexConfigNoReparse(c.path)
	if err != nil {
		return nil, fmt.Errorf("%w: project config validation failed: %v", ErrCodexProjectSourceRootInvalid, err)
	}
	if !present {
		return nil, fmt.Errorf("%w: project Codex config is absent", ErrCodexProjectSourceRootInvalid)
	}
	return data, nil
}

func decodeCodexTOMLBytes(data []byte) (map[string]any, error) {
	var document map[string]any
	if err := toml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("%w: parse Codex config", ErrCodexLayerParseFailed)
	}
	if document == nil {
		document = map[string]any{}
	}
	return document, nil
}

func (c *codexCLI) readRelocationTOML() (map[string]any, error) {
	if !c.isProjectBound() {
		return c.readTOML()
	}
	data, err := c.readRelocationConfigBytes()
	if err != nil {
		return nil, err
	}
	return decodeCodexTOMLBytes(data)
}

func (c *codexCLI) codexConfigScope() string {
	if c.isProjectBound() {
		return "project"
	}
	return "global"
}

// codexDecodedHeaderMap constructs the same map shape readTOML returns after
// TOML serialization. It is deliberately limited to the new header table; the
// surrounding document remains subject to exact semantic readback equality.
func codexDecodedHeaderMap(headers map[string]string) map[string]any {
	decoded := make(map[string]any, len(headers))
	for key, value := range headers {
		decoded[key] = value
	}
	return decoded
}

func (c *codexCLI) codexRelocationResult(req CodexHTTPRelocation, outcome CodexHTTPRelocationOutcome, sourceSnapshot map[string]any) CodexHTTPRelocationResult {
	result := CodexHTTPRelocationResult{
		LogicalSource: req.SourceEntryName, TargetEntry: req.TargetEntryName,
		WriteTarget: "codex_global", DesiredTransport: CodexTransportHTTP,
		CollisionReason: "cross_layer_opposite_transport", Action: "relocate",
		Outcome: outcome, SourceSnapshot: cloneCodexRawEntry(sourceSnapshot),
		Readback: CodexHTTPRelocationReadbackExact,
	}
	if c.isProjectBound() {
		result.WriteTarget = "codex_project"
		result.CollisionReason = ""
		result.Action = "replace"
	}
	return result
}

func cloneCodexDocument(document map[string]any) map[string]any {
	clone := make(map[string]any, len(document))
	for key, value := range document {
		clone[key] = cloneCodexValue(value)
	}
	return clone
}

func cloneCodexValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneCodexDocument(typed)
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneCodexValue(item)
		}
		return clone
	default:
		return value
	}
}

// RestoreRelocatedHTTPEntryFromProvenance rehydrates an inverse only from a
// hash-pinned original and a caller-verified recorded transport tuple. Observed
// current bytes are compared with rendered expectations, never used as proof.
func (c *codexCLI) RestoreRelocatedHTTPEntryFromProvenance(req CodexHTTPInverseRelocation, pinnedOriginal []byte, originalSHA256 string) (CodexHTTPInverseResult, error) {
	var result CodexHTTPInverseResult
	if req.SourceEntryName == "" || req.TargetEntryName == "" || req.Target.Name != req.TargetEntryName || req.Target.URL == "" || req.Target.ToolTimeoutSec < 0 || len(pinnedOriginal) == 0 {
		return result, fmt.Errorf("%w: provenance inverse binding is incomplete", ErrCodexLayerCollisionUnowned)
	}
	if c.isProjectBound() && (req.SourceEntryName != c.projectLogicalEntry || req.TargetEntryName != req.SourceEntryName) {
		return result, fmt.Errorf("%w: provenance inverse differs from project binding", ErrCodexLayerCollisionUnowned)
	}
	original := append([]byte(nil), pinnedOriginal...)
	if originalSHA256 == "" || fmt.Sprintf("%x", sha256.Sum256(original)) != originalSHA256 {
		return result, fmt.Errorf("%w: pinned original fingerprint differs", ErrCodexLayerCollisionUnowned)
	}
	before, err := decodeCodexTOMLBytes(original)
	if err != nil {
		return result, err
	}
	servers, _ := before["mcp_servers"].(map[string]any)
	source, present := servers[req.SourceEntryName].(map[string]any)
	if !present || len(source) == 0 || !reflect.DeepEqual(source, req.SourceSnapshot) {
		return result, fmt.Errorf("%w: pinned original source differs", ErrCodexLayerCollisionUnowned)
	}
	if _, _, err := codexTransportOfEntry(source, req.SourceEntryName); err != nil {
		return result, err
	}
	beforeToken, beforePresent, err := extractTOMLEntryPhysicalToken(original, "mcp_servers", req.SourceEntryName)
	if err != nil || !beforePresent {
		return result, fmt.Errorf("%w: pinned original is not byte-editable", ErrCodexLayerCollisionUnowned)
	}
	applied, err := replaceCodexTransportBytes(original, req.SourceEntryName, req.TargetEntryName, req.Target)
	if err != nil {
		return result, err
	}
	current, err := c.readRelocationConfigBytes()
	if err != nil {
		return result, err
	}
	currentToken, currentPresent, err := extractTOMLEntryPhysicalTokenWithOwnedFooter(current, "mcp_servers", req.TargetEntryName, true)
	if err != nil {
		return result, fmt.Errorf("%w: provenance inverse target is ambiguous", ErrCodexTargetNameConflict)
	}
	if !currentPresent {
		sourceToken, sourcePresent, sourceErr := extractTOMLEntryPhysicalToken(current, "mcp_servers", req.SourceEntryName)
		if sourceErr == nil && sourcePresent && entryPhysicalTokensEqual(sourceToken, beforeToken) {
			return CodexHTTPInverseResult{Outcome: CodexHTTPInverseAlreadyRestored}, nil
		}
		return result, fmt.Errorf("%w: provenance inverse target is absent", ErrCodexTargetNameConflict)
	}
	if req.SourceEntryName == req.TargetEntryName && entryPhysicalTokensEqual(currentToken, beforeToken) {
		return CodexHTTPInverseResult{Outcome: CodexHTTPInverseAlreadyRestored}, nil
	}
	expectedToken, expectedPresent, err := extractTOMLEntryPhysicalTokenWithOwnedFooter(applied, "mcp_servers", req.TargetEntryName, true)
	if err != nil || !expectedPresent {
		return result, fmt.Errorf("%w: rendered provenance target is invalid", ErrCodexLayerCollisionUnowned)
	}
	if !entryPhysicalTokensEqual(currentToken, expectedToken) {
		// Only sources with newly isolated fields could have a different
		// pre-isolation alias. Render it solely as an inverse byte proof.
		for key := range source {
			if !codexHTTPTransportField(key) || codexTransportField(key) {
				continue
			}
			applied, err = renderCodexTransportBytes(original, req.SourceEntryName, req.TargetEntryName, req.Target, codexPreIsolationHTTPProof)
			if err != nil {
				return result, err
			}
			expectedToken, expectedPresent, err = extractTOMLEntryPhysicalTokenWithOwnedFooter(applied, "mcp_servers", req.TargetEntryName, true)
			if err != nil || !expectedPresent {
				return result, fmt.Errorf("%w: rendered pre-isolation target is invalid", ErrCodexLayerCollisionUnowned)
			}
			break
		}
	}
	if !entryPhysicalTokensEqual(currentToken, expectedToken) {
		// Only a validated provenance call admits the canonical new-entry shape
		// used by older relocation writers. Its fields share the AddEntry owner;
		// this is an expected-byte renderer, never a whole-file restore.
		legacyServers := before["mcp_servers"].(map[string]any)
		delete(legacyServers, req.SourceEntryName)
		legacyServers[req.TargetEntryName] = codexNewHTTPEntryFields(req.Target)
		applied, err = toml.Marshal(before)
		if err != nil {
			return result, err
		}
		expectedToken, expectedPresent, err = extractTOMLEntryPhysicalTokenWithOwnedFooter(applied, "mcp_servers", req.TargetEntryName, true)
		if err != nil || !expectedPresent || !entryPhysicalTokensEqual(currentToken, expectedToken) {
			return result, fmt.Errorf("%w: provenance inverse target bytes changed", ErrCodexTargetNameConflict)
		}
	}
	req.SourceSnapshot = cloneCodexRawEntry(source)
	req.exactInverse = cloneCodexHTTPInverseCapsule(&codexHTTPInverseCapsule{
		configPath: c.path, source: req.SourceEntryName, target: req.TargetEntryName,
		entry: req.Target, before: original, applied: applied,
	})
	return c.RestoreRelocatedHTTPEntry(req)
}

// RestoreRelocatedHTTPEntry is the locked-owner lexical compare-and-swap
// inverse. A semantic source snapshot alone cannot restore original syntax.
func (c *codexCLI) RestoreRelocatedHTTPEntry(req CodexHTTPInverseRelocation) (CodexHTTPInverseResult, error) {
	var result CodexHTTPInverseResult
	if req.SourceEntryName == "" || req.TargetEntryName == "" || req.Target.URL == "" || len(req.SourceSnapshot) == 0 {
		return result, fmt.Errorf("%w: inverse relocation requires source, target, hub entry, and source snapshot", ErrCodexLayerCollisionUnowned)
	}
	originalBytes, err := c.readRelocationConfigBytes()
	if err != nil {
		if c.isProjectBound() {
			return result, err
		}
		return result, fmt.Errorf("%w: read global snapshot: %v", ErrCodexLayerCollisionUnowned, err)
	}
	m, err := decodeCodexTOMLBytes(originalBytes)
	if err != nil {
		return result, err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		return result, fmt.Errorf("%w: target global table %q is absent", ErrCodexLayerCollisionUnowned, req.TargetEntryName)
	}
	target, targetExists := servers[req.TargetEntryName].(map[string]any)
	if targetExists {
		if _, _, err := codexTransportOfEntry(target, req.TargetEntryName); err != nil {
			return result, err
		}
	}
	capsule := req.exactInverse
	if capsule == nil || capsule.configPath != c.path || capsule.source != req.SourceEntryName || capsule.target != req.TargetEntryName ||
		!reflect.DeepEqual(codexHTTPTransportFields(capsule.entry), codexHTTPTransportFields(req.Target)) {
		return result, fmt.Errorf("%w: exact inverse preimage proof is required", ErrCodexLayerCollisionUnowned)
	}
	beforeToken, beforePresent, beforeErr := extractTOMLEntryPhysicalToken(capsule.before, "mcp_servers", capsule.source)
	appliedToken, appliedPresent, appliedErr := extractTOMLEntryPhysicalTokenWithOwnedFooter(capsule.applied, "mcp_servers", capsule.target, true)
	if beforeErr != nil || appliedErr != nil || !beforePresent || !appliedPresent {
		return result, fmt.Errorf("%w: inverse byte proof is invalid", ErrCodexLayerCollisionUnowned)
	}
	beforeDocument, err := decodeCodexTOMLBytes(capsule.before)
	if err != nil {
		return result, err
	}
	beforeSource, _ := beforeDocument["mcp_servers"].(map[string]any)[capsule.source].(map[string]any)
	if !reflect.DeepEqual(beforeSource, req.SourceSnapshot) {
		return result, fmt.Errorf("%w: inverse source proof differs", ErrCodexLayerCollisionUnowned)
	}
	currentToken, currentPresent, currentErr := extractTOMLEntryPhysicalTokenWithOwnedFooter(originalBytes, "mcp_servers", capsule.target, true)
	if currentErr != nil {
		return result, fmt.Errorf("%w: selected inverse target is ambiguous", ErrCodexTargetNameConflict)
	}
	if capsule.source == capsule.target && currentPresent && entryPhysicalTokensEqual(currentToken, beforeToken) {
		return CodexHTTPInverseResult{Outcome: CodexHTTPInverseAlreadyRestored}, nil
	}
	if !currentPresent {
		sourceToken, sourcePresent, sourceErr := extractTOMLEntryPhysicalToken(originalBytes, "mcp_servers", capsule.source)
		if sourceErr == nil && sourcePresent && entryPhysicalTokensEqual(sourceToken, beforeToken) {
			return CodexHTTPInverseResult{Outcome: CodexHTTPInverseAlreadyRestored}, nil
		}
		return result, fmt.Errorf("%w: selected inverse target is absent", ErrCodexTargetNameConflict)
	}
	if !entryPhysicalTokensEqual(currentToken, appliedToken) {
		return result, fmt.Errorf("%w: selected inverse target bytes changed", ErrCodexTargetNameConflict)
	}
	if capsule.source != capsule.target {
		if _, present := servers[capsule.source]; present {
			return result, fmt.Errorf("%w: inverse source table is occupied", ErrCodexLayerCollisionUnowned)
		}
	}
	restoredBytes := append([]byte(nil), originalBytes[:currentToken.memberStart]...)
	restoredBytes = append(restoredBytes, beforeToken.memberBytes...)
	restoredBytes = append(restoredBytes, originalBytes[currentToken.memberEnd:]...)
	if err := writeConfigFileWith(req.WriteConfig, c.path, restoredBytes); err != nil {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("CODEX_CLIENT_CONFIG_WRITE_FAILED: %w", err))
	}
	readback, err := c.readRelocationConfigBytes()
	if err != nil || !bytes.Equal(readback, restoredBytes) {
		return result, c.rollbackCodexSnapshot(originalBytes, fmt.Errorf("%w: %v", ErrCodexConfigReadbackFailed, err))
	}
	return CodexHTTPInverseResult{Outcome: CodexHTTPInverseRestored}, nil
}

func (c *codexCLI) rollbackCodexSnapshot(snapshot []byte, cause error) error {
	if rollbackErr := writeConfigFileWith(nil, c.path, snapshot); rollbackErr != nil {
		return errors.Join(cause, fmt.Errorf("%w: restore %s config snapshot: %v", ErrCodexConfigRollbackIncomplete, c.codexConfigScope(), rollbackErr))
	}
	actual, readErr := c.readRelocationConfigBytes()
	if readErr != nil || !bytes.Equal(actual, snapshot) {
		return errors.Join(cause, fmt.Errorf("%w: restore %s config snapshot readback", ErrCodexConfigRollbackIncomplete, c.codexConfigScope()))
	}
	return cause
}

func cloneCodexRawEntry(raw map[string]any) map[string]any {
	clone := make(map[string]any, len(raw))
	for key, value := range raw {
		clone[key] = value
	}
	return clone
}

func codexHubEntryMatches(raw map[string]any, expected MCPEntry) (bool, error) {
	transport, _, err := codexTransportOfEntry(raw, expected.Name)
	if err != nil {
		return false, err
	}
	if transport != CodexTransportHTTP {
		return false, nil
	}
	url, _ := raw["url"].(string)
	if url != expected.URL {
		return false, nil
	}
	timeout, exists := raw["startup_timeout_sec"]
	if !exists || !codexTimeoutEqualsTen(timeout) {
		return false, nil
	}
	toolTimeoutSec, err := codexToolTimeoutSec(raw)
	if err != nil || toolTimeoutSec != expected.ToolTimeoutSec {
		return false, err
	}
	expectedFields := 2
	if expected.ToolTimeoutSec != 0 {
		expectedFields++
	}
	if len(expected.Headers) == 0 {
		return len(raw) == expectedFields, nil
	}
	headers, ok := raw["http_headers"].(map[string]any)
	if !ok || len(headers) != len(expected.Headers) || len(raw) != expectedFields+1 {
		return false, nil
	}
	for key, want := range expected.Headers {
		got, ok := headers[key].(string)
		if !ok || got != want {
			return false, nil
		}
	}
	return true, nil
}

func codexToolTimeoutSec(raw map[string]any) (int, error) {
	value, exists := raw["tool_timeout_sec"]
	if !exists {
		return 0, nil
	}
	var timeout int64
	switch n := value.(type) {
	case int64:
		timeout = n
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) || n > math.MaxInt64 || n < math.MinInt64 {
			return 0, fmt.Errorf("invalid Codex tool_timeout_sec")
		}
		timeout = int64(n)
	default:
		return 0, fmt.Errorf("invalid Codex tool_timeout_sec")
	}
	if timeout < 0 {
		return 0, fmt.Errorf("invalid Codex tool_timeout_sec")
	}
	if int64(int(timeout)) != timeout {
		return 0, fmt.Errorf("invalid Codex tool_timeout_sec")
	}
	return int(timeout), nil
}

func codexTimeoutEqualsTen(value any) bool {
	switch n := value.(type) {
	case int64:
		return n == 10
	case float64:
		return n == 10
	default:
		return false
	}
}

// IsRelayStdio reports false: codex-cli is a URL-native HTTP MCP client.
func (c *codexCLI) IsRelayStdio() bool { return false }

func (c *codexCLI) Exists() bool {
	if c.isProjectBound() {
		_, err := c.readProjectConfigBytes()
		return err == nil
	}
	_, err := os.Stat(c.path)
	return err == nil
}

func (c *codexCLI) Backup() (string, error) {
	if c.isProjectBound() {
		return "", ErrCodexProjectLegacyBackupUnsupported
	}
	return writeBackup(c.path, c.Name(), 0)
}

func (c *codexCLI) BackupKeep(keepN int) (string, error) {
	if c.isProjectBound() {
		return "", ErrCodexProjectLegacyBackupUnsupported
	}
	return writeBackup(c.path, c.Name(), keepN)
}

// InitEmpty seeds ~/.codex/config.toml with an empty `[mcp_servers]`
// TOML table if the file is absent. The table header is intentionally
// declared (rather than dropping an empty file) so a user inspecting
// the stub sees exactly where AddEntry will append new servers.
// codex-cli reads many other settings from the same config.toml, but
// because InitEmpty fires only when the file is missing, no
// user-authored configuration can be clobbered.
func (c *codexCLI) InitEmpty() (created bool, err error) {
	if c.isProjectBound() {
		if _, err := c.readProjectConfigBytes(); err != nil {
			return false, err
		}
		return false, nil
	}
	return EnsureClientConfigStub(c.path, []byte("[mcp_servers]\n"))
}

func (c *codexCLI) Restore(backupPath string) error {
	if c.isProjectBound() {
		return ErrCodexProjectLegacyBackupUnsupported
	}
	// Route the live-config rewrite through WriteConfigFile so
	// production restores inherit the SecureWriteClientConfig pipeline.
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return err
	}
	return WriteConfigFile(c.path, data)
}

// readTOML / writeTOML round-trip through map[string]any so unknown sections survive.
func (c *codexCLI) readTOML() (map[string]any, error) {
	if c.isProjectBound() {
		data, err := c.readProjectConfigBytes()
		if err != nil {
			return nil, err
		}
		return decodeCodexTOMLBytes(data)
	}
	data, err := os.ReadFile(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var m map[string]any
	if err := toml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse %s: %w", c.path, err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func (c *codexCLI) writeTOML(m map[string]any) error {
	return c.writeTOMLWithWriter(m, nil)
}

func (c *codexCLI) writeTOMLWithWriter(m map[string]any, writer WriteConfigFileFunc) error {
	out, err := toml.Marshal(m)
	if err != nil {
		return err
	}
	// Route through WriteConfigFile so production gets the
	// SecureWriteClientConfig pipeline (handle-relative + DACL-bound)
	// for token-bearing rewrites; tests get the os.WriteFile fallback.
	return writeConfigFileWith(writer, c.path, out)
}

func (c *codexCLI) AddEntry(entry MCPEntry) error {
	return c.AddEntryWithConfigWriter(entry, nil)
}

func (c *codexCLI) AddEntryWithConfigWriter(entry MCPEntry, writer WriteConfigFileFunc) error {
	if entry.ToolTimeoutSec < 0 {
		return fmt.Errorf("tool_timeout_sec must be non-negative")
	}
	m, err := c.readTOML()
	if err != nil {
		return err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}
	if existing, present := servers[entry.Name]; present {
		if _, ok := existing.(map[string]any); !ok {
			return fmt.Errorf("%w: entry_type_invalid", ErrCodexLayerParseFailed)
		}
		original, err := c.readRelocationConfigBytes()
		if err != nil {
			return err
		}
		updated, err := replaceCodexTransportBytes(original, entry.Name, entry.Name, entry)
		if err != nil {
			return err
		}
		return writeConfigFileWith(writer, c.path, updated)
	}
	servers[entry.Name] = codexNewHTTPEntryFields(entry)
	m["mcp_servers"] = servers
	return c.writeTOMLWithWriter(m, writer)
}

// codexNewHTTPEntryFields is the single owner of established new-entry defaults.
// Provenance recovery may render this canonical shape without changing policy
// for existing entries or admitting an unproven alias.
func codexNewHTTPEntryFields(entry MCPEntry) map[string]any {
	fields := codexHTTPTransportFields(entry)
	fields["startup_timeout_sec"] = 10.0
	if entry.ToolTimeoutSec > 0 {
		fields["tool_timeout_sec"] = float64(entry.ToolTimeoutSec)
	}
	return fields
}

func (c *codexCLI) RemoveEntry(name string) error {
	m, err := c.readTOML()
	if err != nil {
		return err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		return nil
	}
	delete(servers, name)
	m["mcp_servers"] = servers
	return c.writeTOML(m)
}

func (c *codexCLI) GetEntry(name string) (*MCPEntry, error) {
	m, err := c.readTOML()
	if err != nil {
		return nil, err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		return nil, nil
	}
	raw, ok := servers[name].(map[string]any)
	if !ok {
		return nil, nil
	}
	return codexEntryFromRaw(name, raw)
}

func codexEntryFromRaw(name string, raw map[string]any) (*MCPEntry, error) {
	entry := classifyURLRawEntry(name, raw, "url", "http_headers")
	toolTimeoutSec, err := codexToolTimeoutSec(raw)
	if err != nil {
		return nil, err
	}
	entry.ToolTimeoutSec = toolTimeoutSec
	return entry, nil
}

// managedRegistrationSnapshotFromTable projects one exact Codex table from
// the supplied config bytes. The caller keeps the borrowed data in its owner
// operation; a nil table is a confirmed absence, not a decode failure.
func (c *codexCLI) managedRegistrationSnapshotFromTable(name string, configBytes []byte, table map[string]any) (managedRegistrationRawState, ManagedRegistrationEntrySnapshot, error) {
	if c == nil || name == "" || !filepath.IsAbs(c.ConfigPath()) {
		return managedRegistrationRawState{}, ManagedRegistrationEntrySnapshot{}, managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	raw := managedRegistrationRawState{
		clientID: c.Name(), configPath: c.ConfigPath(), entryName: name,
		config: configBytes, rawExact: true,
	}
	if table != nil {
		entry, err := codexEntryFromRaw(name, table)
		if err != nil {
			return managedRegistrationRawState{}, ManagedRegistrationEntrySnapshot{}, managedRegistrationError(ManagedRegistrationFailureAdapterFailed)
		}
		raw.rawEntry, raw.entry, raw.exists = table, entry, true
	}
	snapshot, err := managedRegistrationSafeSnapshot(raw)
	if err != nil {
		return managedRegistrationRawState{}, ManagedRegistrationEntrySnapshot{}, err
	}
	return raw, snapshot, nil
}

// managedRegistrationSnapshotFromConfigBytes projects an existing table from
// one already bounded read. Missing or non-table entries cannot confirm a
// managed snapshot, even when the extractor reports them as absent.
func (c *codexCLI) managedRegistrationSnapshotFromConfigBytes(name string, configBytes []byte) (managedRegistrationRawState, ManagedRegistrationEntrySnapshot, error) {
	subtree, present, err := c.EntryRawSubtree(configBytes, name)
	if err != nil {
		return managedRegistrationRawState{}, ManagedRegistrationEntrySnapshot{}, managedRegistrationError(ManagedRegistrationFailureSafeProjection)
	}
	table, ok := subtree.(map[string]any)
	if !present || !ok || table == nil {
		return managedRegistrationRawState{}, ManagedRegistrationEntrySnapshot{}, managedRegistrationError(ManagedRegistrationFailurePreconditionConflict)
	}
	return c.managedRegistrationSnapshotFromTable(name, configBytes, table)
}

func (c *codexCLI) CompareAndSetProviderMCPActivation(_ context.Context, req ProviderMCPActivationCASV1) (ProviderMCPActivationResultV1, error) {
	if err := validateProviderActivationCAS(req); err != nil {
		return ProviderMCPActivationResultV1{}, err
	}
	doc, err := c.readTOML()
	if err != nil {
		return ProviderMCPActivationResultV1{}, err
	}
	plugins, ok := doc["plugins"].(map[string]any)
	if !ok {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: plugin subtree missing", ErrProviderSourceChanged)
	}
	plugin, ok := plugins[req.PluginRef].(map[string]any)
	if !ok {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: selected plugin missing", ErrProviderSourceChanged)
	}
	servers, serversPresent := plugin["mcp_servers"].(map[string]any)
	if _, present := plugin["mcp_servers"]; present && !serversPresent {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: plugin MCP subtree invalid", ErrProviderSourceChanged)
	}
	if !serversPresent {
		servers = map[string]any{}
	}
	server, serverPresent := servers[req.ServerName].(map[string]any)
	if _, present := servers[req.ServerName]; present && !serverPresent {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: selected server invalid", ErrProviderSourceChanged)
	}
	if !serverPresent {
		server = map[string]any{}
	}
	activationFingerprint, err := providerActivationFingerprint(server)
	if err != nil {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: activation fingerprint: %v", ErrProviderSourceChanged, err)
	}
	policyFingerprint, err := providerPolicyFingerprint(server)
	if err != nil {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: policy fingerprint: %v", ErrProviderSourceChanged, err)
	}
	if activationFingerprint != req.ExpectedActivationFingerprint || policyFingerprint != req.ExpectedPolicyFingerprint {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: activation or policy changed", ErrProviderSourceChanged)
	}
	prior, priorPresent := server["enabled"]
	priorEnabled, priorValid := prior.(bool)
	if priorPresent && !priorValid {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: enabled is not boolean", ErrProviderSourceChanged)
	}
	if priorPresent == req.DesiredEnabledPresent && (!priorPresent || priorEnabled == req.DesiredEnabled) {
		return ProviderMCPActivationResultV1{
			PriorEnabledPresent:   priorPresent,
			PriorEnabled:          priorEnabled,
			ActivationFingerprint: activationFingerprint,
		}, nil
	}
	if req.DesiredEnabledPresent {
		if !serversPresent {
			plugin["mcp_servers"] = servers
		}
		if !serverPresent {
			servers[req.ServerName] = server
		}
		server["enabled"] = req.DesiredEnabled
	} else {
		delete(server, "enabled")
		if len(server) == 0 {
			delete(servers, req.ServerName)
		}
		if len(servers) == 0 {
			delete(plugin, "mcp_servers")
		}
	}
	if err := c.writeTOML(doc); err != nil {
		return ProviderMCPActivationResultV1{}, err
	}
	activationFingerprint, err = providerActivationFingerprint(server)
	if err != nil {
		return ProviderMCPActivationResultV1{}, fmt.Errorf("%w: post-CAS activation fingerprint: %v", ErrProviderSourceChanged, err)
	}
	return ProviderMCPActivationResultV1{PriorEnabledPresent: priorPresent, PriorEnabled: priorEnabled, ActivationFingerprint: activationFingerprint}, nil
}

// LatestBackupPath delegates to the shared helper.
func (c *codexCLI) LatestBackupPath() (string, bool, error) {
	if c.isProjectBound() {
		return "", false, ErrCodexProjectLegacyBackupUnsupported
	}
	return latestBackup(c.path, c.Name())
}

// RestoreEntryFromBackup reads the TOML backup, extracts the
// [mcp_servers.<name>] table (if present), and writes it over the live
// config's corresponding entry. Other [mcp_servers.*] tables are left
// untouched.
//
// Defensively refuses if the backup's copy of the named entry is
// already in hub-HTTP form (has a `url` key and no `command` key) —
// see ErrBackupEntryAlreadyMigrated.
func (c *codexCLI) RestoreEntryFromBackup(backupPath, name string) error {
	return c.restoreEntryFromBackup(backupPath, name, false)
}

// RestoreEntryFromBackupForRollback restores the backup's entry verbatim,
// bypassing the ErrBackupEntryAlreadyMigrated guard (see the interface
// doc on Client.RestoreEntryFromBackupForRollback). Install rollback and
// Serena migrate rollback use it when the timestamped backup is the source of
// truth.
func (c *codexCLI) RestoreEntryFromBackupForRollback(backupPath, name string) error {
	return c.restoreEntryFromBackup(backupPath, name, true)
}

func (c *codexCLI) RestoreEntryFromBackupForRollbackWithConfigWriter(backupPath, name string, writer WriteConfigFileFunc) error {
	return c.restoreEntryFromBackupWithWriter(backupPath, name, true, writer)
}

// restoreEntryFromBackup is the shared body. When allowHubEntry is false
// (demigrate) it refuses a hub-HTTP-shaped backup entry with
// ErrBackupEntryAlreadyMigrated; when true (migrate rollback) it writes
// the backup bytes verbatim regardless of shape.
func (c *codexCLI) restoreEntryFromBackup(backupPath, name string, allowHubEntry bool) error {
	return c.restoreEntryFromBackupWithWriter(backupPath, name, allowHubEntry, nil)
}

func (c *codexCLI) restoreEntryFromBackupWithWriter(backupPath, name string, allowHubEntry bool, writer WriteConfigFileFunc) error {
	if c.isProjectBound() {
		return ErrCodexProjectLegacyBackupUnsupported
	}
	backupData, err := os.ReadFile(backupPath)
	if err != nil {
		return fmt.Errorf("read backup %s: %w", backupPath, err)
	}
	// Re-attach the backup file path to any error the path-free core returns, so
	// the file-backed demigrate/rollback caller keeps a "which backup failed"
	// diagnostic (the core stays path-free for Phase 3's in-memory snapshot
	// bytes). %w preserves ErrBackupEntryAlreadyMigrated for errors.Is callers.
	if err := c.restoreEntryFromBytes(backupData, name, allowHubEntry, writer); err != nil {
		return fmt.Errorf("restore backup %s: %w", backupPath, err)
	}
	return nil
}

// restoreEntryFromBytes is the post-ReadFile restore core: given the
// already-read backup bytes it parses them, reads the live config once, and
// surgically restores (or strips) the named entry.
// restoreEntryFromBackupWithWriter is the thin file-reading wrapper over this
// core. The parse error omits the source path because this core also serves
// callers that pass in-memory bytes with no backing file.
func (c *codexCLI) restoreEntryFromBytes(backupData []byte, name string, allowHubEntry bool, writer WriteConfigFileFunc) error {
	// err is declared here because the os.ReadFile that previously declared it
	// now lives in the wrapper; the demigrate branch below assigns it via
	// `liveMap, err = c.readTOML()`.
	var err error
	var backupMap map[string]any
	if len(backupData) > 0 {
		if err := toml.Unmarshal(backupData, &backupMap); err != nil {
			return fmt.Errorf("parse backup: %w", err)
		}
	}
	if backupMap == nil {
		backupMap = map[string]any{}
	}
	backupServers, _ := backupMap["mcp_servers"].(map[string]any)

	// The live map is read exactly ONCE per path and never falls back to a stale
	// snapshot (design round-7, Sol+Terra P1). Rollback (allowHubEntry=true) reads
	// AFTER the whole-file recovery helper so the surgical write reflects current
	// on-disk state; demigrate (false) keeps its single early read.
	var liveMap map[string]any
	var liveServers map[string]any
	if allowHubEntry {
		// Whole-file-gone recovery FIRST (design round-5): SecureWrite path #1 may have
		// REMOVED the write-target file (target entry + siblings). Recover the whole
		// backup before the entry-scoped skip, which would else false-skip the
		// both-absent case or surgically recreate only the target entry (losing siblings).
		if handled, werr := wholeFileRestoreIfWriteTargetGone(c.path, backupData); handled {
			return werr
		}
		// The helper fell through (handled=false) — either the common file-present
		// path #2, or a create/no-replace CONFLICT (an external process recreated
		// c.path, possibly with a NEW sibling S', in the stat→create window; the
		// no-replace create sees EEXIST and did NOT publish the backup bytes). Read
		// the live map ONCE here, AFTER the helper, and treat it as AUTHORITATIVE:
		// the surgical write below (unlike the JSONC bodies' setMember/deleteMember,
		// which re-read at mutate time) serializes THIS whole map, so it must reflect
		// current on-disk state and preserve S' rather than clobber it. For the
		// non-race path #2 the read equals the pre-helper state (no-op-equivalent).
		// A read FAILURE (transient / partial TOML written by the racing recreate)
		// must ABORT with that error — it flows to the Install rollback closure
		// (InstallClientRollbackIncompleteError) so adopt PRESERVES the provenance;
		// it must NEVER fall back to a stale/earlier map and silently clobber S'
		// while reporting success (design round-7, Sol+Terra P1). Still under the
		// single withConfigLock hold, so this stays TOCTOU-free.
		freshMap, rerr := c.readTOML()
		if rerr != nil {
			return rerr
		}
		liveMap = freshMap
		liveServers, _ = liveMap["mcp_servers"].(map[string]any)
		if liveServers == nil {
			liveServers = map[string]any{}
		}
		// Rollback-only atomic entry-scoped skip-if-unchanged (design round-4): the
		// live read above + the write below run under the SAME withConfigLock hold, so
		// this compare-then-restore is TOCTOU-free. If the write-target already holds
		// the backup's entry value (the client was never mutated, or a sibling edit
		// left THIS entry untouched) return nil WITHOUT writing — no redundant/damaging
		// restore.
		le, lp := liveServers[name]
		be, bp := backupServers[name]
		if entryRestoreIsNoop(le, lp, be, bp) {
			return nil
		}
	} else {
		// Demigrate path: single early read, unchanged. It keeps its
		// ErrBackupEntryAlreadyMigrated guard (below) exactly as before.
		liveMap, err = c.readTOML()
		if err != nil {
			return err
		}
		liveServers, _ = liveMap["mcp_servers"].(map[string]any)
		if liveServers == nil {
			liveServers = map[string]any{}
		}
	}
	if backupServers != nil {
		if backupEntry, present := backupServers[name]; present {
			// Defensive: refuse hub-HTTP-shaped backup entries for
			// Codex CLI (loopback `url` present, `command` absent).
			// User-configured remote HTTP entries (non-loopback url)
			// pass through. The rollback caller (allowHubEntry=true)
			// bypasses this guard to restore the pre-reconcile legacy
			// hub entry verbatim.
			if !allowHubEntry {
				if rawMap, ok := backupEntry.(map[string]any); ok {
					if isHubURLShapeEntry(rawMap, "url") {
						return ErrBackupEntryAlreadyMigrated
					}
				}
			}
			liveServers[name] = backupEntry
			liveMap["mcp_servers"] = liveServers
			return c.writeTOMLWithWriter(liveMap, writer)
		}
	}
	delete(liveServers, name)
	liveMap["mcp_servers"] = liveServers
	return c.writeTOMLWithWriter(liveMap, writer)
}

// AllStdioEntries returns every stdio entry from [mcp_servers.*].
func (c *codexCLI) AllStdioEntries() ([]StdioEntry, error) {
	m, err := c.readTOML()
	if err != nil {
		return nil, err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	return collectStdioEntries(servers), nil
}

// FindStdioLanguageServerEntries scans [mcp_servers.*] for stdio
// entries matching the mcp-language-server invocation pattern.
func (c *codexCLI) FindStdioLanguageServerEntries() ([]LanguageServerStdioEntry, error) {
	m, err := c.readTOML()
	if err != nil {
		return nil, err
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	return findLanguageServerStdioInMap(servers), nil
}

// BackupContainsEntry reports whether the backup file at backupPath
// has an [mcp_servers.<name>] table.
func (c *codexCLI) BackupContainsEntry(backupPath, name string) (bool, error) {
	if c.isProjectBound() {
		return false, ErrCodexProjectLegacyBackupUnsupported
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return false, fmt.Errorf("read backup %s: %w", backupPath, err)
	}
	if len(data) == 0 {
		return false, nil
	}
	var m map[string]any
	if err := toml.Unmarshal(data, &m); err != nil {
		return false, fmt.Errorf("parse backup %s: %w", backupPath, err)
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		return false, nil
	}
	// Require the entry to be a table (map). A scalar value would
	// be malformed in TOML at this path; treat as absent so
	// sentinel fallback refuses rather than silently writes
	// corrupted data via RestoreEntryFromBackup.
	entry, ok := servers[name].(map[string]any)
	return ok && entry != nil, nil
}

// BackupEntryIsHubManaged reports whether [mcp_servers.<name>] in the
// TOML backup at backupPath is in Codex CLI's hub-HTTP shape (loopback
// `url` present, `command` absent). See Client.BackupEntryIsHubManaged.
func (c *codexCLI) BackupEntryIsHubManaged(backupPath, name string) (bool, error) {
	if c.isProjectBound() {
		return false, ErrCodexProjectLegacyBackupUnsupported
	}
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return false, fmt.Errorf("read backup %s: %w", backupPath, err)
	}
	if len(data) == 0 {
		return false, nil
	}
	var m map[string]any
	if err := toml.Unmarshal(data, &m); err != nil {
		return false, fmt.Errorf("parse backup %s: %w", backupPath, err)
	}
	servers, _ := m["mcp_servers"].(map[string]any)
	if servers == nil {
		return false, nil
	}
	entry, ok := servers[name].(map[string]any)
	if !ok || entry == nil {
		return false, nil
	}
	return isHubURLShapeEntry(entry, "url"), nil
}

const CodexSharedStdioReplaySchemaV1 = "codex-shared-stdio-replay-v1"

var ErrCodexSharedStdioReplayEvidenceInvalid = errors.New("CODEX_SHARED_STDIO_REPLAY_EVIDENCE_INVALID")
var ErrCodexSharedStdioReplayTokenChanged = errors.New("CODEX_SHARED_STDIO_REPLAY_TOKEN_CHANGED")

type CodexSharedStdioReplayEvidenceV1 struct {
	Schema               string                             `json:"schema"`
	TargetSHA256         string                             `json:"target_sha256"`
	OriginalGlobal       []byte                             `json:"original_global"`
	OriginalGlobalSHA256 string                             `json:"original_global_sha256"`
	BeforeToken          []byte                             `json:"before_token"`
	AppliedToken         []byte                             `json:"applied_token"`
	GlobalLocation       CodexConfiguredGlobalLocationV1    `json:"global_location"`
	Sources              []CodexSharedStdioSourceEvidenceV1 `json:"sources"`
}

func (CodexSharedStdioReplayEvidenceV1) String() string {
	return "shared STDIO replay evidence (private)"
}
func (v CodexSharedStdioReplayEvidenceV1) GoString() string { return v.String() }

func CloneCodexSharedStdioReplayEvidence(v CodexSharedStdioReplayEvidenceV1) CodexSharedStdioReplayEvidenceV1 {
	v.OriginalGlobal = bytes.Clone(v.OriginalGlobal)
	v.BeforeToken = bytes.Clone(v.BeforeToken)
	v.AppliedToken = bytes.Clone(v.AppliedToken)
	v.GlobalLocation = cloneCodexConfiguredGlobalLocation(v.GlobalLocation)
	sources := make([]CodexSharedStdioSourceEvidenceV1, len(v.Sources))
	for i, source := range v.Sources {
		sources[i] = cloneCodexSharedStdioSourceEvidence(source)
	}
	v.Sources = sources
	return v
}

type CodexSharedStdioMutationState string
type CodexSharedStdioTokenState string

const (
	CodexSharedStdioNoChange       CodexSharedStdioMutationState = "no-change"
	CodexSharedStdioWriteAttempted CodexSharedStdioMutationState = "write-attempted"
	CodexSharedStdioPublished      CodexSharedStdioMutationState = "published"
	CodexSharedStdioBefore         CodexSharedStdioTokenState    = "before"
	CodexSharedStdioApplied        CodexSharedStdioTokenState    = "applied"
)

type CodexSharedStdioMutationResult struct {
	State                CodexSharedStdioMutationState
	DesiredToken         CodexSharedStdioTokenState
	ExpectedConfigSHA256 string
}
type CodexSharedStdioWriteScope func(func(*ConfigWriteSnapshot, func(ConfigWriteRequest) error) (CodexSharedStdioMutationResult, error)) (CodexSharedStdioMutationResult, error)
type CodexSharedStdioRelocation struct {
	SourceEntryName string
	TargetEntryName string
	Target          MCPEntry
	Evidence        CodexSharedStdioReplayEvidenceV1
	CurrentSources  []*CodexConfiguredProjectProfile
}
type CodexSharedStdioInverseRelocation struct {
	SourceEntryName string
	TargetEntryName string
	Target          MCPEntry
	Evidence        CodexSharedStdioReplayEvidenceV1
	CurrentSources  []*CodexConfiguredProjectProfile
}

func validateCodexSharedStdioTarget(name string, target MCPEntry) error {
	if name == "" || target.Name != name || target.RelayExePath != "mcphub" || target.RelayURL == "" || target.URL != "" || len(target.Headers) != 0 || len(target.Env) != 0 || len(target.Raw) != 0 || target.RelayServer != "" || target.RelayDaemon != "" {
		return ErrCodexDesiredTransportInvalid
	}
	return nil
}

// Evidence validation never creates a live profile or native write capability.
// The exact frozen token remains the replay comparison/splice operand.
func ValidateCodexSharedStdioReplayEvidence(v CodexSharedStdioReplayEvidenceV1, name string, target MCPEntry) error {
	if err := validateCodexSharedStdioTarget(name, target); err != nil {
		return errors.Join(ErrCodexSharedStdioReplayEvidenceInvalid, err)
	}
	if v.Schema != CodexSharedStdioReplaySchemaV1 || !codexSharedStdioDigest(v.TargetSHA256) || v.OriginalGlobalSHA256 != codexAttachmentSHA(v.OriginalGlobal) || len(v.BeforeToken) == 0 || len(v.AppliedToken) == 0 || len(v.Sources) == 0 || v.GlobalLocation.LogicalPath == "" || v.GlobalLocation.ReferentPath == "" {
		return ErrCodexSharedStdioReplayEvidenceInvalid
	}
	if err := validateCodexSharedStdioFrozenTokens(v.OriginalGlobal, name, target, v.BeforeToken, v.AppliedToken); err != nil {
		return errors.Join(ErrCodexSharedStdioReplayEvidenceInvalid, err)
	}
	previous := ""
	for _, source := range v.Sources {
		actual, err := CodexProjectIdentitySHA256ForRoot(source.ProjectRoot)
		if err != nil || actual != source.ProjectIdentitySHA256 || source.ProjectIdentitySHA256 <= previous || source.ProjectConfigPath != filepath.Join(source.ProjectRoot, ".codex", "config.toml") || !codexSharedStdioDigest(source.ProjectFileIdentitySHA256) || !codexSharedStdioDigest(source.ReplayContextSHA256) || source.ProjectSHA256 != codexAttachmentSHA(source.ProjectBytes) {
			return errors.Join(ErrCodexSharedStdioReplayEvidenceInvalid, err)
		}
		if _, err := decodeCodexConfiguredMCP(source.ConfiguredPayload, name); err != nil {
			return errors.Join(ErrCodexSharedStdioReplayEvidenceInvalid, err)
		}
		previous = source.ProjectIdentitySHA256
	}
	for index, rows := range [][]CodexConfiguredGlobalLocationRowV1{v.GlobalLocation.LogicalRows, v.GlobalLocation.ReferentRows} {
		if len(rows) == 0 {
			return ErrCodexSharedStdioReplayEvidenceInvalid
		}
		expectedPath := v.GlobalLocation.LogicalPath
		if index == 1 {
			expectedPath = v.GlobalLocation.ReferentPath
			if rows[len(rows)-1].Kind != "regular" {
				return ErrCodexSharedStdioReplayEvidenceInvalid
			}
		}
		if rows[len(rows)-1].Path != expectedPath {
			return ErrCodexSharedStdioReplayEvidenceInvalid
		}
		for _, row := range rows {
			if row.Path == "" || !codexConfiguredIdentityComplete(row.Identity) || (row.Kind != "directory" && row.Kind != "symlink" && row.Kind != "regular") || (row.Kind == "symlink") != (row.RawLinkTarget != nil) {
				return ErrCodexSharedStdioReplayEvidenceInvalid
			}
		}
	}
	return nil
}
func codexSharedStdioDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, c := range value {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// The caller receives a genuine native profile AFTER all write/lock scopes have
// settled; this comparison uses the same decoder as the original source owner.
func ValidateCodexSharedStdioOriginalSource(ctx context.Context, current *CodexConfiguredProjectProfile, original CodexSharedStdioSourceEvidenceV1, location CodexConfiguredGlobalLocationV1) error {
	if err := current.ValidateSharedStdioReplaySource(ctx, original, location); err != nil {
		return err
	}
	expected, err := decodeCodexConfiguredMCP(original.ConfiguredPayload, current.logical)
	if err != nil {
		return errors.Join(ErrCodexSharedStdioReplaySourceChanged, err)
	}
	if !reflect.DeepEqual(expected, current.configured) {
		return ErrCodexSharedStdioReplaySourceChanged
	}
	return nil
}

// Called only by the existing paired coordinator after all original locks have
// entered. Bytes come from the transaction-issued snapshot, never serialized DATA.
func (c *codexCLI) mutateSharedStdioEntry(ctx context.Context, name string, evidence CodexSharedStdioReplayEvidenceV1, desired CodexSharedStdioTokenState, snapshot *ConfigWriteSnapshot, publish func(ConfigWriteRequest) error) (result CodexSharedStdioMutationResult, retErr error) {
	if c == nil || c.isProjectBound() || ctx == nil || snapshot == nil || publish == nil {
		return result, ErrConfigWriteSnapshotConflict
	}
	if err := snapshot.ValidateObservedCapture(ctx, evidence.GlobalLocation.ReferentPath); err != nil {
		return result, err
	}
	output, changed, err := replaceCodexSharedStdioFrozenToken(snapshot.contents, name, evidence, desired)
	if err != nil {
		return result, err
	}
	if desired == CodexSharedStdioApplied && changed && !bytes.Equal(snapshot.contents, evidence.OriginalGlobal) {
		return result, ErrProjectClientPlanStale
	}
	result.DesiredToken, result.ExpectedConfigSHA256 = desired, codexAttachmentSHA(output)
	if !changed {
		result.State = CodexSharedStdioNoChange
		return result, nil
	}
	result.State = CodexSharedStdioWriteAttempted
	if err := publish(ConfigWriteRequest{Context: ctx, Path: evidence.GlobalLocation.ReferentPath, Contents: output, ExpectedSnapshot: snapshot}); err != nil {
		return result, err
	}
	result.State = CodexSharedStdioPublished
	return result, nil
}
