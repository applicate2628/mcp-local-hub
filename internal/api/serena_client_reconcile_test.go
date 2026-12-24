package api

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"mcp-local-hub/internal/clients"
)

// okPing is a readiness ping that always reports the GUI live. Used by
// tests that are not exercising the fail-closed discovery path.
func okPing(context.Context, int) error             { return nil }
func okGUIIdentity(context.Context, int, int) error { return nil }

// testReadLegacyPidport is test-only compatibility input. Production api has
// no pidport parser: composition injects internal/gui.ReadPidport to avoid an
// api -> gui dependency inversion.
func testReadLegacyPidport(path string) (int, int, error) {
	b, err := readStateFileInodeAnchored(path)
	if err != nil {
		return 0, 0, err
	}
	parts := strings.Fields(string(b))
	if len(parts) != 2 {
		return 0, 0, errors.New("malformed test pidport")
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, err
	}
	port, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, err
	}
	return pid, port, nil
}

// seedPidport writes a "<PID> <PORT>\n" pidport file into a temp dir and
// returns its path. Mirrors gui.formatPidport's exact byte layout so the
// api-side parser (parseGUIPidportFile) reads it identically to
// gui.ReadPidport.
func seedPidport(t *testing.T, pid, port int) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "gui.pidport")
	body := strconv.Itoa(pid) + " " + strconv.Itoa(port) + "\n"
	if err := WriteStateFileBytesAtomic(p, []byte(body)); err != nil {
		t.Fatalf("seed pidport: %v", err)
	}
	return p
}

// reconcileFakeClient is a minimal in-memory clients.Client used by the
// reconcile tests that do not need real adapter file formats. It records
// AddEntry / RemoveEntry calls and can be configured to fail AddEntry to
// exercise the "legacy removed only after rewrite success" ordering
// invariant. Named distinctly from register_test.go's fakeClient (which
// implements only a subset of the interface).
type reconcileFakeClient struct {
	name               string
	exists             bool
	entries            map[string]clients.MCPEntry
	addErr             error // when non-nil, AddEntry returns it
	addAppliesOnErr    bool
	removeErr          error
	removeAppliesOnErr bool
	getEntryOverride   *clients.MCPEntry
	backupPath         string // path BackupKeep returns (default "/fake/bak")
	backupCount        int
	addCalls           int
	removeCalls        int
	restoreCalls       int    // RestoreEntryFromBackup + ...ForRollback invocation count
	rollbackCalls      int    // RestoreEntryFromBackupForRollback invocation count only
	restoreFrom        string // last backupPath passed to a restore call
	restoreErr         error  // when non-nil, the restore call returns it
}

func newReconcileFakeClient(name string) *reconcileFakeClient {
	return &reconcileFakeClient{name: name, exists: true, entries: map[string]clients.MCPEntry{}}
}

func (f *reconcileFakeClient) Name() string       { return f.name }
func (f *reconcileFakeClient) ConfigPath() string { return "/fake/" + f.name }
func (f *reconcileFakeClient) Exists() bool       { return f.exists }

// IsRelayStdio mirrors the real per-name relay-stdio classification so a
// fake constructed with name "antigravity"/"zed" behaves like the real
// relay-stdio adapter (true) and every URL-native fake reports false.
func (f *reconcileFakeClient) IsRelayStdio() bool { return clients.IsRelayStdio(f.name) }
func (f *reconcileFakeClient) backupReturn() string {
	if f.backupPath != "" {
		return f.backupPath
	}
	return "/fake/bak"
}
func (f *reconcileFakeClient) Backup() (string, error) {
	f.backupCount++
	return f.backupReturn(), nil
}
func (f *reconcileFakeClient) BackupKeep(int) (string, error) {
	f.backupCount++
	return f.backupReturn(), nil
}
func (f *reconcileFakeClient) Restore(string) error { return nil }
func (f *reconcileFakeClient) AddEntry(e clients.MCPEntry) error {
	f.addCalls++
	if f.addErr != nil {
		if f.addAppliesOnErr {
			f.entries[e.Name] = e
		}
		return f.addErr
	}
	f.entries[e.Name] = intendedEntryReadbackProjection(f, e)
	return nil
}
func (f *reconcileFakeClient) RemoveEntry(name string) error {
	f.removeCalls++
	if f.removeErr != nil {
		if f.removeAppliesOnErr {
			delete(f.entries, name)
		}
		return f.removeErr
	}
	delete(f.entries, name)
	return nil
}
func (f *reconcileFakeClient) GetEntry(name string) (*clients.MCPEntry, error) {
	if f.getEntryOverride != nil {
		cp := *f.getEntryOverride
		return &cp, nil
	}
	e, ok := f.entries[name]
	if !ok {
		return nil, nil
	}
	cp := e
	return &cp, nil
}

func (f *reconcileFakeClient) ConditionalEntryMutation(req clients.ConditionalEntryMutationRequest) (out clients.EntryMutationObserved) {
	before, err := f.GetEntry(req.EntryName)
	out.Before = before
	if err != nil {
		out.ObservationErr = err
		return out
	}
	if req.ExpectedLive == nil || !req.ExpectedLive(before) {
		out.PreconditionConflict = true
		out.PreparationErr = clients.ErrEntryMutationPreconditionConflict
		return out
	}
	if req.BackupKeepN != nil {
		out.BackupPath, out.PreparationErr = f.BackupKeep(*req.BackupKeepN)
		if out.PreparationErr != nil {
			return out
		}
	}
	if req.BeforeMutation != nil {
		out.PreparationErr = req.BeforeMutation(clients.EntryMutationPreparation{
			Before: before, BackupPath: out.BackupPath,
		})
		if out.PreparationErr != nil {
			return out
		}
	}
	out.Invoked = true
	if req.Operation == clients.EntryMutationAdd {
		out.MutationErr = f.AddEntry(req.Entry)
	} else {
		out.MutationErr = f.RemoveEntry(req.EntryName)
	}
	out.After, out.ObservationErr = f.GetEntry(req.EntryName)
	return out
}
func (f *reconcileFakeClient) LatestBackupPath() (string, bool, error) { return "", false, nil }
func (f *reconcileFakeClient) RestoreEntryFromBackup(backupPath, _ string) error {
	f.restoreCalls++
	f.restoreFrom = backupPath
	return f.restoreErr
}

// RestoreEntryFromBackupForRollback records into the SAME counters as
// RestoreEntryFromBackup so the reconcile-rollback compensator
// (RestoreSerenaReconcileApplied, which calls this guard-bypassing variant)
// is observable by the existing assertions. rollbackCalls additionally
// distinguishes which variant fired.
func (f *reconcileFakeClient) RestoreEntryFromBackupForRollback(backupPath, _ string) error {
	f.restoreCalls++
	f.rollbackCalls++
	f.restoreFrom = backupPath
	return f.restoreErr
}
func (f *reconcileFakeClient) BackupContainsEntry(string, string) (bool, error) { return false, nil }
func (f *reconcileFakeClient) BackupEntryIsHubManaged(string, string) (bool, error) {
	return false, nil
}
func (f *reconcileFakeClient) AllStdioEntries() ([]clients.StdioEntry, error) { return nil, nil }
func (f *reconcileFakeClient) FindStdioLanguageServerEntries() ([]clients.LanguageServerStdioEntry, error) {
	return nil, nil
}
func (f *reconcileFakeClient) InitEmpty() (bool, error) { return false, nil }

var _ clients.Client = (*reconcileFakeClient)(nil)

// fakeReconcileClientMap builds a {name -> adapter} map covering exactly the
// in-scope serena reconcile client set with reconcileFakeClient adapters.
func fakeReconcileClientMap() map[string]clients.Client {
	m := map[string]clients.Client{}
	for _, name := range serenaReconcileClientSet() {
		m[name] = newReconcileFakeClient(name)
	}
	return m
}

// TestSerenaClientReconcile_DiscoversPortFromLivePidport_FailsClosedWhenAbsent
// verifies the load-bearing fail-closed discovery contract:
//   - the router URL port comes from the seeded pidport (NOT a guess);
//   - a missing pidport fails closed with NO client write;
//   - a ping failure (e.g. a non-listening port) fails closed with NO
//     client write.
func TestSerenaClientReconcile_DiscoversPortFromLivePidport_FailsClosedWhenAbsent(t *testing.T) {
	managedEntriesTestHelper(t) // RecordManagedEntry needs a hardened state dir

	// (1) Happy path: port comes from the pidport.
	t.Run("port_from_pidport", func(t *testing.T) {
		pp := seedPidport(t, 4242, 9137)
		cs := fakeReconcileClientMap()
		report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			PidportPath:    pp,
			Ping:           okPing,
			VerifyIdentity: okGUIIdentity,
			Clients:        cs,
		})
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if len(report.Applied) == 0 {
			t.Fatalf("expected applied rewrites, got none")
		}
		want := "http://127.0.0.1:9137/serena/mcp"
		for _, a := range report.Applied {
			if a.URL != want {
				t.Errorf("client %s URL = %q, want %q", a.Client, a.URL, want)
			}
		}
		// And the URL the adapter actually stored carries the pidport port.
		cc := cs["claude-code"].(*reconcileFakeClient)
		if got := cc.entries["serena"].URL; got != want {
			t.Errorf("stored claude-code serena URL = %q, want %q", got, want)
		}
	})

	// (2) Missing pidport: fail closed, no write.
	t.Run("missing_pidport_fails_closed", func(t *testing.T) {
		cs := fakeReconcileClientMap()
		_, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			PidportPath:    filepath.Join(t.TempDir(), "does-not-exist.pidport"),
			Ping:           okPing,
			VerifyIdentity: okGUIIdentity,
			Clients:        cs,
		})
		if !errors.Is(err, ErrSerenaReconcileGUINotLive) {
			t.Fatalf("expected ErrSerenaReconcileGUINotLive, got %v", err)
		}
		for name, c := range cs {
			if fc := c.(*reconcileFakeClient); fc.addCalls != 0 {
				t.Errorf("client %s: AddEntry called %d times on fail-closed path; want 0", name, fc.addCalls)
			}
		}
	})

	// (3) Ping failure (simulating a non-listening / stale bound port):
	//     fail closed, no write.
	t.Run("ping_failure_fails_closed", func(t *testing.T) {
		pp := seedPidport(t, 4242, 65530) // a real port number, but nothing is listening
		cs := fakeReconcileClientMap()
		failPing := func(context.Context, int) error { return errors.New("connection refused") }
		_, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			PidportPath:    pp,
			Ping:           failPing,
			VerifyIdentity: okGUIIdentity,
			Clients:        cs,
		})
		if !errors.Is(err, ErrSerenaReconcileGUINotLive) {
			t.Fatalf("expected ErrSerenaReconcileGUINotLive on ping failure, got %v", err)
		}
		for name, c := range cs {
			if fc := c.(*reconcileFakeClient); fc.addCalls != 0 {
				t.Errorf("client %s: AddEntry called %d times after ping failure; want 0", name, fc.addCalls)
			}
		}
	})

	// (4) Port==0 placeholder (GUI wrote pidport before binding): fail
	//     closed even before the ping.
	t.Run("zero_port_placeholder_fails_closed", func(t *testing.T) {
		pp := seedPidport(t, 4242, 0)
		cs := fakeReconcileClientMap()
		pingCalled := false
		_, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			PidportPath: pp,
			Ping:        func(context.Context, int) error { pingCalled = true; return nil },
			Clients:     cs,
		})
		if !errors.Is(err, ErrSerenaReconcileGUINotLive) {
			t.Fatalf("expected ErrSerenaReconcileGUINotLive for port=0, got %v", err)
		}
		if pingCalled {
			t.Errorf("ping should not run for an unusable (0) port")
		}
	})
}

// TestSerenaClientReconcile_PortOverride covers sub-increment 2a's
// SerenaReconcileOpts.Port seam — the `mcphub install --reconcile-mcp-front`
// command's port source, distinct from the pidport-discovery path every
// other existing caller (migrate_serena.go) still uses unchanged.
func TestSerenaClientReconcile_PortOverride(t *testing.T) {
	managedEntriesTestHelper(t)

	// (1) Port>0 + live Ping: writes the router URL at Port, and
	//     PidportPath/ReadPidport/VerifyIdentity are never consulted (left
	//     zero-valued here — a pidport-discovery attempt would fail closed
	//     since PidportPath is empty, proving this path truly bypasses it).
	t.Run("port_override_bypasses_pidport_discovery", func(t *testing.T) {
		cs := fakeReconcileClientMap()
		report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			Port:    9137,
			Ping:    okPing,
			Clients: cs,
		})
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if len(report.Applied) == 0 {
			t.Fatalf("expected applied rewrites, got none")
		}
		want := "http://127.0.0.1:9137/serena/mcp"
		for _, a := range report.Applied {
			if a.URL != want {
				t.Errorf("client %s URL = %q, want %q", a.Client, a.URL, want)
			}
		}
	})

	// (2) Port>0 + failing Ping: fails closed with ErrSerenaReconcileRouteNotLive
	//     (the Port-path sentinel, distinct from ErrSerenaReconcileGUINotLive),
	//     zero client writes. Mutation-proven: removing the ping call from
	//     resolveSerenaReconcilePort's Port>0 branch makes this sub-test fail
	//     because err becomes nil and every client gets a written entry.
	t.Run("port_override_ping_failure_fails_closed", func(t *testing.T) {
		cs := fakeReconcileClientMap()
		failPing := func(context.Context, int) error { return errors.New("connection refused") }
		_, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			Port:    9137,
			Ping:    failPing,
			Clients: cs,
		})
		if !errors.Is(err, ErrSerenaReconcileRouteNotLive) {
			t.Fatalf("expected ErrSerenaReconcileRouteNotLive, got %v", err)
		}
		if errors.Is(err, ErrSerenaReconcileGUINotLive) {
			t.Fatalf("Port-path failure must NOT satisfy errors.Is(ErrSerenaReconcileGUINotLive) — it is a distinct sentinel with route-specific remediation text")
		}
		for name, c := range cs {
			if fc := c.(*reconcileFakeClient); fc.addCalls != 0 {
				t.Errorf("client %s: AddEntry called %d times after port-override ping failure; want 0", name, fc.addCalls)
			}
		}
	})

	// (3) Port==0 (the zero value, every existing caller's default): still
	//     goes through pidport discovery, unaffected by the new field's
	//     existence. Guards against a regression where Port's mere presence
	//     in the struct accidentally short-circuits the pidport path.
	t.Run("zero_port_falls_back_to_pidport_discovery_unchanged", func(t *testing.T) {
		pp := seedPidport(t, 4242, 9125)
		cs := fakeReconcileClientMap()
		report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
			PidportPath:    pp,
			Ping:           okPing,
			VerifyIdentity: okGUIIdentity,
			Clients:        cs,
		})
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		want := "http://127.0.0.1:9125/serena/mcp"
		for _, a := range report.Applied {
			if a.URL != want {
				t.Errorf("client %s URL = %q, want %q (pidport-discovered port, unaffected by the Port field)", a.Client, a.URL, want)
			}
		}
	})
}

// TestSerenaClientReconcile_RejectsStalePidportSpoofedRouter verifies the
// production discovery path does not trust a stale pidport port even when a
// local listener fully mimics the /serena/mcp readiness signature AND echoes
// the recorded PID back from /api/ping. The dead-GUI variant is rejected at
// the cheap liveness pre-check (the recorded GUI PID is gone); the OS-level
// owner proof (TestDefaultGUIPidportIdentityCheck_OSPortOwnerProof) covers the
// live-attacker variant. The self-reported /api/ping PID is deliberately NOT
// trusted — it is forgeable from the world-readable pidport file (bot PR #252
// P1), so the spoof's echo must NOT satisfy the check.
func TestSerenaClientReconcile_RejectsStalePidportSpoofedRouter(t *testing.T) {
	managedEntriesTestHelper(t)

	const stalePID = 999999999
	spoof := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ping":
			// Attacker echoes the recorded PID from the world-readable pidport
			// file. The new OS-level proof ignores this self-report entirely.
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"pid":999999999}`))
		case SerenaRouterURLPath:
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"spoof"},"capabilities":{}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer spoof.Close()

	port := spoof.Listener.Addr().(*net.TCPAddr).Port
	pp := seedPidport(t, stalePID, port)
	cs := fakeReconcileClientMap()

	_, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath: pp,
		Clients:     cs,
	})
	if !errors.Is(err, ErrSerenaReconcileGUINotLive) {
		t.Fatalf("expected ErrSerenaReconcileGUINotLive for stale pidport spoof, got %v", err)
	}
	if !strings.Contains(err.Error(), "recorded process is not alive") {
		t.Fatalf("expected stale PID liveness diagnostic, got %v", err)
	}
	for name, c := range cs {
		if fc := c.(*reconcileFakeClient); fc.addCalls != 0 {
			t.Errorf("client %s: AddEntry called %d times for spoofed stale pidport; want 0", name, fc.addCalls)
		}
	}
}

// TestDefaultGUIPidportIdentityCheck_OSPortOwnerProof exercises the OS-level
// port-owner identity proof that REPLACED the forgeable self-reported HTTP-PID
// check (bot PR #252 P1). It seams the two OS lookups
// (loopbackPortOwnerFn / guiImageForPIDFn) so the cases run hermetically on
// every platform — no real netstat / process table required. The recorded PID
// is this test process's own live PID so the cheap liveness pre-check passes
// and control reaches the seamed owner+image steps.
//
// Cases:
//   - correct owner + mcphub image           → PASS (the only accept path)
//   - owner PID mismatch                      → reject (different process owns
//     the loopback port — stale GUI gone / attacker reused the port)
//   - foreign image owning the port           → reject (port owner is not the
//     mcphub binary)
//   - OS port-owner resolution fails (err)    → reject (e.g. POSIX fail-closed
//     stub or netstat failure — never fall back to a self-report)
//   - no owner found (ok=false)               → reject (dead/stale port)
//   - image lookup fails                       → reject
//   - recorded PID dead                        → reject (liveness pre-check)
func TestDefaultGUIPidportIdentityCheck_OSPortOwnerProof(t *testing.T) {
	const port = 9137
	livePID := os.Getpid() // this test process is alive → passes processAlive

	// saveSeams snapshots and restores the package seams around each subtest so
	// one case's fake does not leak into another (mirrors the file's other
	// seam-overriding tests, which use t.Cleanup-style restoration).
	saveSeams := func(t *testing.T) {
		t.Helper()
		origOwner := loopbackPortOwnerFn
		origImage := guiImageForPIDFn
		t.Cleanup(func() {
			loopbackPortOwnerFn = origOwner
			guiImageForPIDFn = origImage
		})
	}

	t.Run("correct_owner_and_mcphub_image_passes", func(t *testing.T) {
		saveSeams(t)
		loopbackPortOwnerFn = func(p int) (int, bool, error) {
			if p != port {
				t.Errorf("owner lookup got port %d, want %d", p, port)
			}
			return livePID, true, nil
		}
		guiImageForPIDFn = func(pid int) (string, bool) {
			if pid != livePID {
				t.Errorf("image lookup got pid %d, want owner %d", pid, livePID)
			}
			return "mcphub.exe", true
		}
		if err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port); err != nil {
			t.Fatalf("correct owner + mcphub image must pass; got %v", err)
		}
	})

	t.Run("owner_pid_mismatch_rejects", func(t *testing.T) {
		saveSeams(t)
		// The OS reports a DIFFERENT process owns the loopback port (the
		// live-attacker spoof scenario: attacker holds the port, but its PID is
		// not the recorded GUI PID).
		loopbackPortOwnerFn = func(int) (int, bool, error) { return livePID + 1, true, nil }
		guiImageForPIDFn = func(int) (string, bool) {
			t.Errorf("image lookup must NOT run once the owner PID already mismatched")
			return "mcphub.exe", true
		}
		err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port)
		if err == nil {
			t.Fatal("owner PID mismatch must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "is owned by PID") {
			t.Fatalf("expected owner-mismatch diagnostic, got %v", err)
		}
	})

	t.Run("foreign_image_owning_port_rejects", func(t *testing.T) {
		saveSeams(t)
		loopbackPortOwnerFn = func(int) (int, bool, error) { return livePID, true, nil }
		guiImageForPIDFn = func(int) (string, bool) { return "python.exe", true }
		err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port)
		if err == nil {
			t.Fatal("a foreign image owning the port must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "is not the mcphub GUI binary") {
			t.Fatalf("expected foreign-image diagnostic, got %v", err)
		}
	})

	t.Run("os_owner_resolution_error_rejects", func(t *testing.T) {
		saveSeams(t)
		// Models the POSIX fail-closed stub / a netstat failure: never fall
		// back to a self-reported PID.
		loopbackPortOwnerFn = func(int) (int, bool, error) {
			return 0, false, errors.New("netstat -ano failed")
		}
		guiImageForPIDFn = func(int) (string, bool) {
			t.Errorf("image lookup must NOT run when owner resolution errored")
			return "", false
		}
		err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port)
		if err == nil {
			t.Fatal("owner-resolution error must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "resolve OS owner of loopback port") {
			t.Fatalf("expected owner-resolution-error diagnostic, got %v", err)
		}
	})

	t.Run("no_owner_found_rejects", func(t *testing.T) {
		saveSeams(t)
		loopbackPortOwnerFn = func(int) (int, bool, error) { return 0, false, nil }
		err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port)
		if err == nil {
			t.Fatal("no owner found must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "no process owns loopback LISTENING port") {
			t.Fatalf("expected no-owner diagnostic, got %v", err)
		}
	})

	t.Run("image_lookup_failure_rejects", func(t *testing.T) {
		saveSeams(t)
		loopbackPortOwnerFn = func(int) (int, bool, error) { return livePID, true, nil }
		guiImageForPIDFn = func(int) (string, bool) { return "", false }
		err := defaultGUIPidportIdentityCheck(context.Background(), livePID, port)
		if err == nil {
			t.Fatal("image-lookup failure must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "could not resolve the image of port-") {
			t.Fatalf("expected image-resolution diagnostic, got %v", err)
		}
	})

	t.Run("recorded_pid_dead_rejects_before_os_lookup", func(t *testing.T) {
		saveSeams(t)
		const deadPID = 999999999
		loopbackPortOwnerFn = func(int) (int, bool, error) {
			t.Errorf("owner lookup must NOT run once the recorded PID is already dead")
			return deadPID, true, nil
		}
		err := defaultGUIPidportIdentityCheck(context.Background(), deadPID, port)
		if err == nil {
			t.Fatal("a dead recorded PID must fail closed; got nil")
		}
		if !strings.Contains(err.Error(), "recorded process is not alive") {
			t.Fatalf("expected dead-PID diagnostic, got %v", err)
		}
	})
}

// TestDefaultRouterReadinessPing_RequiresSerenaRouterSignature is the bot PR #248
// P1 guard: the REAL readiness ping must REJECT a non-serena-router response (a
// stale pidport's port reused by another local HTTP server), not accept any HTTP
// status. The mcphub serena router answers a non-POST (our HEAD) with 405 +
// Allow: POST, DELETE; anything else must fail closed so the reconcile never rewrites
// client configs to an unrelated service.
func TestDefaultRouterReadinessPing_RequiresSerenaRouterSignature(t *testing.T) {
	portOf := func(t *testing.T, ts *httptest.Server) int {
		t.Helper()
		return ts.Listener.Addr().(*net.TCPAddr).Port
	}
	// serenaRouterStub mimics the GUI serena router: a non-POST request gets
	// 405 + Allow: POST, DELETE (the route signature); a POST (our MCP initialize probe)
	// gets either a valid JSON-RPC initialize result (serveLifecycle=true →
	// router-completion landed) or a params.name rejection (serveLifecycle=false →
	// the current tool-only router that has no MCP lifecycle).
	serenaRouterStub := func(serveLifecycle bool) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != SerenaRouterURLPath {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST, DELETE")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if serveLifecycle {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Mcp-Session-Id", "serena-readiness-session")
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"serena"},"capabilities":{}}}`))
				return
			}
			http.Error(w, "missing required field: params.name", http.StatusBadRequest)
		}))
	}

	// (1) Full router (405 signature AND serves initialize) → ping passes.
	full := serenaRouterStub(true)
	defer full.Close()
	if err := defaultRouterReadinessPing(context.Background(), portOf(t, full)); err != nil {
		t.Errorf("serena router that serves initialize must pass; got %v", err)
	}

	// (2) Serena-router signature but NO MCP lifecycle (the current tool-only
	//     router) → fail closed (bot PR #248 P2): never point a client at a
	//     router that cannot complete initialize.
	noLifecycle := serenaRouterStub(false)
	defer noLifecycle.Close()
	if err := defaultRouterReadinessPing(context.Background(), portOf(t, noLifecycle)); err == nil {
		t.Errorf("a serena router that rejects initialize must fail closed; got nil")
	}

	// (3) Unrelated server (200 on everything) → fails the 405/Allow signature.
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()
	if err := defaultRouterReadinessPing(context.Background(), portOf(t, other)); err == nil {
		t.Errorf("a non-router server (200 OK) must fail closed; got nil")
	}

	// (4) Unrelated server (404) → fails the 405/Allow signature.
	notfound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer notfound.Close()
	if err := defaultRouterReadinessPing(context.Background(), portOf(t, notfound)); err == nil {
		t.Errorf("a non-router server (404) must fail closed; got nil")
	}
}

func TestResolveSerenaClientEndpointForTarget_UsesLiveRouterAuthority(t *testing.T) {
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != SerenaRouterURLPath {
			http.NotFound(w, r)
			return
		}
		switch r.Method {
		case http.MethodHead:
			w.Header().Set("Allow", "POST, DELETE")
			w.WriteHeader(http.StatusMethodNotAllowed)
		case http.MethodPost:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "endpoint-projection-test")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2024-11-05","serverInfo":{"name":"serena"},"capabilities":{}}}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer router.Close()
	port := router.Listener.Addr().(*net.TCPAddr).Port

	for _, tc := range []struct {
		name   string
		target ClientRoutingTarget
		mode   string
	}{
		{
			name:   "gui compatibility",
			target: ClientRoutingTarget{Mode: MCPFrontRoutingTargetGUI, Port: port},
			mode:   "gui-compat",
		},
		{
			name:   "mcp front",
			target: ClientRoutingTarget{Mode: MCPFrontRoutingTargetFront, Port: port, Generation: 7},
			mode:   "mcp-front",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			endpoint, err := ResolveSerenaClientEndpointForTarget(context.Background(), tc.target)
			if err != nil {
				t.Fatalf("resolve endpoint: %v", err)
			}
			if endpoint.ClientEndpoint != SerenaRouterClientURL(port) {
				t.Fatalf("client endpoint = %q, want %q", endpoint.ClientEndpoint, SerenaRouterClientURL(port))
			}
			if endpoint.EndpointMode != tc.mode {
				t.Fatalf("endpoint mode = %q, want %q", endpoint.EndpointMode, tc.mode)
			}
			if !endpoint.Ready || endpoint.ReadinessStage != "ready" {
				t.Fatalf("endpoint readiness = ready:%v stage:%q, want ready:true stage:ready", endpoint.Ready, endpoint.ReadinessStage)
			}
		})
	}
}

func TestResolveSerenaClientEndpointForTarget_FailsWithTypedReadinessStage(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	_, err = ResolveSerenaClientEndpointForTarget(context.Background(), ClientRoutingTarget{
		Mode: MCPFrontRoutingTargetGUI,
		Port: port,
	})
	if err == nil {
		t.Fatal("dead router port must fail closed")
	}
	var unready *SerenaClientEndpointUnreadyError
	if !errors.As(err, &unready) {
		t.Fatalf("error type = %T (%v), want *SerenaClientEndpointUnreadyError", err, err)
	}
	if unready.Stage != MCPFrontProbeStageShapeTransport {
		t.Fatalf("unready stage = %q, want %q", unready.Stage, MCPFrontProbeStageShapeTransport)
	}
}

// TestSerenaAuthorityJoin_LegacyEntryProjectorAbsent prevents reintroducing a
// weaker two-input projector. ProjectSerenaWorkspaceSnapshot is the sole
// projection owner because it joins all authority rows from one snapshot.
func TestSerenaAuthorityJoin_LegacyEntryProjectorAbsent(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "serena_client_reconcile.go", nil, 0)
	if err != nil {
		t.Fatalf("parse reconcile source: %v", err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "ProjectSerenaWorkspaceEntry" {
			t.Fatal("legacy two-input projector must remain absent; use ProjectSerenaWorkspaceSnapshot")
		}
	}
}

func serenaAuthorityJoinHealthyInput() SerenaWorkspaceProjectionInputV1 {
	const (
		workspaceKey  = "project-key"
		workspacePath = "/workspace/project"
		taskName      = `\mcp-local-hub-serena-project-key`
		proxyPort     = 9150
		routerPort    = 9121
		generation    = 7
	)
	return SerenaWorkspaceProjectionInputV1{
		Mode: SerenaWorkspaceProjectionModeSnapshot,
		RegistryRows: []WorkspaceEntry{{
			WorkspaceKey: workspaceKey, WorkspacePath: workspacePath,
			Language: SerenaLanguageSentinel, Backend: SerenaServerName,
			Port: proxyPort, TaskName: taskName, Languages: []string{"cpp"},
		}},
		SupervisorIntent: SupervisorIntentFile{Version: 1, Daemons: []SupervisorDaemon{{
			TaskName: taskName, Server: SerenaServerName, Workspace: workspacePath, Port: proxyPort,
		}}},
		StatusRows: []DaemonStatus{{
			TaskName: strings.TrimPrefix(taskName, `\`), Server: SerenaServerName, Backend: SerenaServerName, Workspace: workspacePath,
			Port: proxyPort, State: "Running",
			ReadinessObservation: &DaemonReadinessObservationV1{
				TaskName: strings.TrimPrefix(taskName, `\`), Port: proxyPort,
				CurrentPIDGeneration: generation, ObservedPIDGeneration: generation,
			},
		}},
		Readiness: ReadinessSnapshotV1{Settled: true, Daemons: []DaemonReadinessV1{{
			TaskName: taskName, Port: proxyPort, PIDGeneration: generation,
			ServiceState: ServiceStateRunning, Stage: ReadinessStageComplete, Settled: true,
		}}},
		Endpoint: SerenaClientEndpoint{
			ClientEndpoint: SerenaRouterClientURL(routerPort), EndpointMode: SerenaEndpointModeMCPFront,
			RouterPort: routerPort, Ready: true, ReadinessStage: SerenaEndpointReadinessReady,
		},
	}
}

func legacySerenaAuthorityJoinInput(t *testing.T) SerenaWorkspaceProjectionInputV1 {
	t.Helper()
	raw := json.RawMessage(`{"state":"running","daemons":[{"task_name":"mcp-local-hub-serena-project-key","server":"serena","daemon":"project-key","workspace":"/workspace/project","port":9150,"state":"Running","current_pid":4242}]}`)
	rows, err := decodeSupervisorIPCStatusResult(raw)
	if err != nil {
		t.Fatalf("decode legacy supervisor status: %v", err)
	}
	if len(rows) != 1 || rows[0].ReadinessObservation != nil {
		t.Fatalf("legacy status rows = %+v, want one row with absent readiness observation", rows)
	}
	readiness, err := NewAPI().AssessReadinessFromStatusRowsWithOptions(context.Background(), rows, nil, ReadinessStatusRowsOptionsV1{})
	if err != nil {
		t.Fatalf("reduce legacy supervisor status readiness: %v", err)
	}
	in := serenaAuthorityJoinHealthyInput()
	in.StatusRows = rows
	in.Readiness = readiness
	return in
}

func legacyStoppedSerenaAuthorityJoinInput(t *testing.T) SerenaWorkspaceProjectionInputV1 {
	t.Helper()
	raw := json.RawMessage(`{"state":"running","daemons":[{"task_name":"mcp-local-hub-serena-project-key","server":"serena","daemon":"project-key","workspace":"/workspace/project","port":9150,"state":"Stopped"}]}`)
	rows, err := decodeSupervisorIPCStatusResult(raw)
	if err != nil {
		t.Fatalf("decode stopped legacy supervisor status: %v", err)
	}
	if len(rows) != 1 || rows[0].State != "Stopped" || rows[0].PID != 0 || rows[0].ReadinessObservation != nil {
		t.Fatalf("stopped legacy status rows = %+v, want stopped PID-zero row with absent readiness observation", rows)
	}
	readiness, err := NewAPI().AssessReadinessFromStatusRowsWithOptions(context.Background(), rows, nil, ReadinessStatusRowsOptionsV1{})
	if err != nil {
		t.Fatalf("reduce stopped legacy supervisor status readiness: %v", err)
	}
	in := serenaAuthorityJoinHealthyInput()
	in.StatusRows = rows
	in.Readiness = readiness
	return in
}

func TestSerenaAuthorityJoin_LegacyAbsentObservationSnapshotRetainsUnready(t *testing.T) {
	in := legacySerenaAuthorityJoinInput(t)
	out, err := ProjectSerenaWorkspaceSnapshot(in)
	if err != nil {
		t.Fatalf("legacy snapshot: %v", err)
	}
	if len(out.Workspaces) != 1 || len(out.StatusRows) != 1 {
		t.Fatalf("legacy snapshot cardinality = workspaces:%d status:%d, want 1:1", len(out.Workspaces), len(out.StatusRows))
	}
	workspace := out.Workspaces[0]
	if workspace.ServiceState != ServiceStateStarting || workspace.ReadinessStage != ReadinessStageWrapperStart || workspace.ReadinessSettled || workspace.ClientEndpoint != "" {
		t.Fatalf("legacy workspace = %+v, want Starting/wrapper_start/unsettled without endpoint", workspace)
	}
	status := out.StatusRows[0]
	if status.ServiceState != ServiceStateStarting || status.ReadinessStage != ReadinessStageWrapperStart || status.ReadinessSettled || status.ReadinessObservation != nil {
		t.Fatalf("legacy status = %+v, want Starting/wrapper_start/unsettled with absent observation preserved", status)
	}
}

func TestSerenaAuthorityJoin_LegacyAbsentObservationRequireSettledFailsGeneration(t *testing.T) {
	in := legacySerenaAuthorityJoinInput(t)
	in.Mode = SerenaWorkspaceProjectionModeRequireSettled
	out, err := ProjectSerenaWorkspaceSnapshot(in)
	var mismatch *SerenaWorkspaceStateMismatchError
	if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchGeneration {
		t.Fatalf("error = %T (%v), want typed generation_mismatch", err, err)
	}
	if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
		t.Fatalf("strict legacy mismatch returned partial output: %+v", out)
	}
}

func TestSerenaAuthorityJoin_LegacyAbsentObservationStoppedModes(t *testing.T) {
	for _, mode := range []SerenaWorkspaceProjectionMode{SerenaWorkspaceProjectionModeSnapshot, SerenaWorkspaceProjectionModeRequireSettled} {
		t.Run(string(mode), func(t *testing.T) {
			in := legacyStoppedSerenaAuthorityJoinInput(t)
			in.Mode = mode
			out, err := ProjectSerenaWorkspaceSnapshot(in)
			if mode == SerenaWorkspaceProjectionModeRequireSettled {
				var unready *SerenaWorkspaceProxyUnreadyError
				if !errors.As(err, &unready) || unready.ServiceState != ServiceStateStopped || unready.Stage != ReadinessStageWrapperStart || !unready.Settled {
					t.Fatalf("require-settled error = %T (%v), want stopped proxy-unready", err, err)
				}
				if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
					t.Fatalf("require-settled stopped output = %+v, want no partial output", out)
				}
				return
			}
			if err != nil || len(out.Workspaces) != 1 || len(out.StatusRows) != 1 {
				t.Fatalf("snapshot stopped output = %+v err=%v", out, err)
			}
			workspace, status := out.Workspaces[0], out.StatusRows[0]
			if workspace.ServiceState != ServiceStateStopped || workspace.ReadinessStage != ReadinessStageWrapperStart || !workspace.ReadinessSettled || workspace.ClientEndpoint != "" ||
				status.ServiceState != ServiceStateStopped || status.ReadinessStage != ReadinessStageWrapperStart || !status.ReadinessSettled || status.ReadinessObservation != nil {
				t.Fatalf("snapshot stopped workspace/status = %+v / %+v", workspace, status)
			}
		})
	}
}

func TestSerenaAuthorityJoin_LegacyStoppedNilObservationRejectsContradictions(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SerenaWorkspaceProjectionInputV1)
	}{
		{"raw state", func(in *SerenaWorkspaceProjectionInputV1) { in.StatusRows[0].State = "Unknown" }},
		{"raw positive PID", func(in *SerenaWorkspaceProjectionInputV1) { in.StatusRows[0].PID = 17 }},
		{"raw negative PID", func(in *SerenaWorkspaceProjectionInputV1) { in.StatusRows[0].PID = -1 }},
		{"reduced process state", func(in *SerenaWorkspaceProjectionInputV1) { in.Readiness.Daemons[0].ProcessState = "Running" }},
		{"reduced PID", func(in *SerenaWorkspaceProjectionInputV1) { in.Readiness.Daemons[0].PID = 17 }},
		{"reduced generation", func(in *SerenaWorkspaceProjectionInputV1) { in.Readiness.Daemons[0].PIDGeneration = 1 }},
		{"reduced service state", func(in *SerenaWorkspaceProjectionInputV1) {
			in.Readiness.Daemons[0].ServiceState = ServiceStateStarting
		}},
		{"reduced stage", func(in *SerenaWorkspaceProjectionInputV1) {
			in.Readiness.Daemons[0].Stage = ReadinessStageUpstreamListener
		}},
		{"reduced unsettled", func(in *SerenaWorkspaceProjectionInputV1) { in.Readiness.Daemons[0].Settled = false }},
		{"reduced failure", func(in *SerenaWorkspaceProjectionInputV1) {
			in.Readiness.Daemons[0].Failure = &ReadinessFailureV1{Stage: ReadinessStageWrapperStart, FailureID: "forced"}
		}},
	} {
		for _, mode := range []SerenaWorkspaceProjectionMode{SerenaWorkspaceProjectionModeSnapshot, SerenaWorkspaceProjectionModeRequireSettled} {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				in := legacyStoppedSerenaAuthorityJoinInput(t)
				in.Mode = mode
				tc.mutate(&in)
				out, err := ProjectSerenaWorkspaceSnapshot(in)
				var mismatch *SerenaWorkspaceStateMismatchError
				if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchGeneration || len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
					t.Fatalf("contradiction result = %+v err=%T(%v), want generation mismatch without output", out, err, err)
				}
			})
		}
	}

	for _, tc := range []struct {
		name  string
		state string
		pid   int
	}{
		{name: "unknown", state: "Unknown"},
		{name: "positive PID", state: "Stopped", pid: 17},
		{name: "negative PID", state: "Stopped", pid: -1},
	} {
		for _, mode := range []SerenaWorkspaceProjectionMode{SerenaWorkspaceProjectionModeSnapshot, SerenaWorkspaceProjectionModeRequireSettled} {
			t.Run("reduced_"+tc.name+"/"+string(mode), func(t *testing.T) {
				in := legacyStoppedSerenaAuthorityJoinInput(t)
				in.StatusRows[0].State = tc.state
				in.StatusRows[0].PID = tc.pid
				readiness, err := NewAPI().AssessReadinessFromStatusRowsWithOptions(context.Background(), in.StatusRows, nil, ReadinessStatusRowsOptionsV1{})
				if err != nil {
					t.Fatal(err)
				}
				in.Readiness = readiness
				in.Mode = mode
				out, err := ProjectSerenaWorkspaceSnapshot(in)
				if mode == SerenaWorkspaceProjectionModeSnapshot {
					if err != nil || len(out.Workspaces) != 1 || out.Workspaces[0].ServiceState != ServiceStateStarting || out.Workspaces[0].ReadinessStage != ReadinessStageWrapperStart || out.Workspaces[0].ReadinessSettled {
						t.Fatalf("actual reducer snapshot = %+v err=%v, want starting legacy projection", out, err)
					}
					return
				}
				var mismatch *SerenaWorkspaceStateMismatchError
				if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchGeneration || len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
					t.Fatalf("actual reducer strict result = %+v err=%T(%v), want generation mismatch without output", out, err, err)
				}
			})
		}
	}
}

func TestSerenaAuthorityJoin_PresentInvalidGenerationFailsBothModes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SerenaWorkspaceProjectionInputV1)
	}{
		{"zero", func(in *SerenaWorkspaceProjectionInputV1) {
			in.StatusRows[0].ReadinessObservation.CurrentPIDGeneration = 0
			in.StatusRows[0].ReadinessObservation.ObservedPIDGeneration = 0
			in.Readiness.Daemons[0].PIDGeneration = 0
		}},
		{"unequal", func(in *SerenaWorkspaceProjectionInputV1) {
			in.StatusRows[0].ReadinessObservation.ObservedPIDGeneration = 8
			in.Readiness.Daemons[0].PIDGeneration = 8
		}},
	} {
		for _, mode := range []SerenaWorkspaceProjectionMode{SerenaWorkspaceProjectionModeSnapshot, SerenaWorkspaceProjectionModeRequireSettled} {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				in := serenaAuthorityJoinHealthyInput()
				in.Mode = mode
				tc.mutate(&in)
				out, err := ProjectSerenaWorkspaceSnapshot(in)
				var mismatch *SerenaWorkspaceStateMismatchError
				if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchGeneration {
					t.Fatalf("error = %T (%v), want typed generation_mismatch", err, err)
				}
				if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
					t.Fatalf("generation mismatch returned partial output: %+v", out)
				}
			})
		}
	}
}

func TestSerenaAuthorityJoin_RegistryIntentProxyPortMismatch(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	in.SupervisorIntent.Daemons[0].Port = 9151
	out, err := ProjectSerenaWorkspaceSnapshot(in)
	if err == nil {
		t.Fatal("registry/intent port mismatch must fail closed")
	}
	var mismatch *SerenaWorkspaceStateMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("error type = %T (%v), want *SerenaWorkspaceStateMismatchError", err, err)
	}
	if mismatch.Kind != SerenaWorkspaceStateMismatchProxyPort {
		t.Fatalf("mismatch kind = %q, want %q", mismatch.Kind, SerenaWorkspaceStateMismatchProxyPort)
	}
	if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
		t.Fatalf("contradictory authorities returned partial output: %+v", out)
	}
}

func TestSerenaAuthorityJoin_IntentStatusProxyPortMismatch(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	in.StatusRows[0].Port = 9151
	in.StatusRows[0].ReadinessObservation.Port = 9151
	in.Readiness.Daemons[0].Port = 9151
	for _, mode := range []SerenaWorkspaceProjectionMode{
		SerenaWorkspaceProjectionModeSnapshot,
		SerenaWorkspaceProjectionModeRequireSettled,
	} {
		in.Mode = mode
		out, err := ProjectSerenaWorkspaceSnapshot(in)
		var mismatch *SerenaWorkspaceStateMismatchError
		if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchProxyPort {
			t.Fatalf("mode %q: error = %T (%v), want typed proxy port mismatch", mode, err, err)
		}
		if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
			t.Fatalf("mode %q: mismatch returned partial output: %+v", mode, out)
		}
	}
}

func TestSerenaAuthorityJoin_WorkspaceMismatchNamesPathOperands(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	in.StatusRows[0].Workspace = "/workspace/status-other"

	_, err := ProjectSerenaWorkspaceSnapshot(in)
	var mismatch *SerenaWorkspaceStateMismatchError
	if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchWorkspace {
		t.Fatalf("error = %T (%v), want typed workspace_mismatch", err, err)
	}
	for _, want := range []string{
		`registry_workspace_path="/workspace/project"`,
		`intent_workspace="/workspace/project"`,
		`status_workspace="/workspace/status-other"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
	}
}

func TestSerenaAuthorityJoin_AlignedProxyUnready(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	in.StatusRows[0].State = "Starting"
	in.Readiness.Settled = false
	in.Readiness.Daemons[0].ServiceState = ServiceStateStarting
	in.Readiness.Daemons[0].Stage = ReadinessStageUpstreamListener
	in.Readiness.Daemons[0].Settled = false

	out, err := ProjectSerenaWorkspaceSnapshot(in)
	if err != nil {
		t.Fatalf("snapshot must retain aligned unready row: %v", err)
	}
	if len(out.Workspaces) != 1 || out.Workspaces[0].ClientEndpoint != "" {
		t.Fatalf("snapshot workspace = %+v, want one endpoint-suppressed row", out.Workspaces)
	}
	if out.Workspaces[0].ServiceState != ServiceStateStarting || out.Workspaces[0].ReadinessStage != ReadinessStageUpstreamListener || out.Workspaces[0].ReadinessSettled {
		t.Fatalf("snapshot readiness = %+v, want Starting/upstream_listener/unsettled", out.Workspaces[0])
	}

	in.Mode = SerenaWorkspaceProjectionModeRequireSettled
	out, err = ProjectSerenaWorkspaceSnapshot(in)
	var unready *SerenaWorkspaceProxyUnreadyError
	if !errors.As(err, &unready) {
		t.Fatalf("require-settled error = %T (%v), want *SerenaWorkspaceProxyUnreadyError", err, err)
	}
	if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
		t.Fatalf("require-settled unready returned partial output: %+v", out)
	}
}

func TestSerenaAuthorityJoin_ClientRouteUnready(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	in.Endpoint = SerenaClientEndpoint{RouterPort: 9121, ReadinessStage: "initialize"}

	out, err := ProjectSerenaWorkspaceSnapshot(in)
	if err != nil {
		t.Fatalf("snapshot must retain aligned route-unready row: %v", err)
	}
	if len(out.Workspaces) != 1 || out.Workspaces[0].ClientEndpoint != "" || out.Workspaces[0].ServiceState != ServiceStateDegraded {
		t.Fatalf("snapshot route-unready projection = %+v", out.Workspaces)
	}

	in.Mode = SerenaWorkspaceProjectionModeRequireSettled
	out, err = ProjectSerenaWorkspaceSnapshot(in)
	var unready *SerenaClientEndpointUnreadyError
	if !errors.As(err, &unready) {
		t.Fatalf("require-settled error = %T (%v), want *SerenaClientEndpointUnreadyError", err, err)
	}
	if unready.Stage != MCPFrontProbeStage("initialize") {
		t.Fatalf("route-unready stage = %q, want initialize", unready.Stage)
	}
	if len(out.Workspaces) != 0 || len(out.StatusRows) != 0 {
		t.Fatalf("route-unready returned partial output: %+v", out)
	}
}

func TestSerenaAuthorityJoin_HealthyProjectsOnlyRouterEndpoint(t *testing.T) {
	out, err := ProjectSerenaWorkspaceSnapshot(serenaAuthorityJoinHealthyInput())
	if err != nil {
		t.Fatalf("healthy authority join: %v", err)
	}
	if len(out.Workspaces) != 1 || len(out.StatusRows) != 1 {
		t.Fatalf("healthy output cardinality = workspaces:%d status:%d", len(out.Workspaces), len(out.StatusRows))
	}
	if got := out.Workspaces[0].ClientEndpoint; got != SerenaRouterClientURL(9121) {
		t.Fatalf("client endpoint = %q, want router URL", got)
	}
	if got := out.Workspaces[0].WorkspaceProxyPort; got != 9150 {
		t.Fatalf("workspace proxy port = %d, want 9150", got)
	}
}

func TestStatusInternal_SerenaProjectionReusesHeldStatusSnapshot(t *testing.T) {
	in := serenaAuthorityJoinHealthyInput()
	stateDir := t.TempDir()
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	registryPath := filepath.Join(t.TempDir(), "workspaces.yaml")
	previousRegistryPath := defaultRegistryPathFn
	defaultRegistryPathFn = func() (string, error) { return registryPath, nil }
	t.Cleanup(func() { defaultRegistryPathFn = previousRegistryPath })
	registry := NewRegistry(registryPath)
	registry.Workspaces = append([]WorkspaceEntry(nil), in.RegistryRows...)
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(intentPath, &in.SupervisorIntent); err != nil {
		t.Fatal(err)
	}
	dials := 0
	previousDial := statusInternalDialFn
	statusInternalDialFn = func(context.Context) ([]DaemonStatus, error) {
		dials++
		return cloneDaemonStatusRows(in.StatusRows), nil
	}
	t.Cleanup(func() { statusInternalDialFn = previousDial })
	previousEndpoint := serenaWorkspaceProjectionEndpointFn
	serenaWorkspaceProjectionEndpointFn = func(*API, context.Context) (SerenaClientEndpoint, error) { return in.Endpoint, nil }
	t.Cleanup(func() { serenaWorkspaceProjectionEndpointFn = previousEndpoint })

	rows, err := NewAPI().statusInternal(context.Background())
	if err != nil {
		t.Fatalf("statusInternal: %v", err)
	}
	if dials != 1 {
		t.Fatalf("status IPC dials = %d, want one held snapshot", dials)
	}
	if len(rows) != 1 || rows[0].Port != 9150 {
		t.Fatalf("status projection = %+v, want one projected Serena row on port 9150", rows)
	}
}

func TestStatusInternal_LegacySerenaWireReturnsUnreadyRow(t *testing.T) {
	in := legacySerenaAuthorityJoinInput(t)
	stateDir := t.TempDir()
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	registryPath := filepath.Join(t.TempDir(), "workspaces.yaml")
	previousRegistryPath := defaultRegistryPathFn
	defaultRegistryPathFn = func() (string, error) { return registryPath, nil }
	t.Cleanup(func() { defaultRegistryPathFn = previousRegistryPath })
	registry := NewRegistry(registryPath)
	registry.Workspaces = append([]WorkspaceEntry(nil), in.RegistryRows...)
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(intentPath, &in.SupervisorIntent); err != nil {
		t.Fatal(err)
	}
	dials := 0
	previousDial := statusInternalDialFn
	statusInternalDialFn = func(context.Context) ([]DaemonStatus, error) {
		dials++
		return cloneDaemonStatusRows(in.StatusRows), nil
	}
	t.Cleanup(func() { statusInternalDialFn = previousDial })
	previousEndpoint := serenaWorkspaceProjectionEndpointFn
	serenaWorkspaceProjectionEndpointFn = func(*API, context.Context) (SerenaClientEndpoint, error) { return in.Endpoint, nil }
	t.Cleanup(func() { serenaWorkspaceProjectionEndpointFn = previousEndpoint })

	rows, err := NewAPI().statusInternal(context.Background())
	if err != nil {
		t.Fatalf("statusInternal legacy wire: %v", err)
	}
	if dials != 1 {
		t.Fatalf("status IPC dials = %d, want one held snapshot", dials)
	}
	if len(rows) != 1 || rows[0].ServiceState != ServiceStateStarting || rows[0].ReadinessStage != ReadinessStageWrapperStart || rows[0].ReadinessSettled || rows[0].ReadinessObservation != nil {
		t.Fatalf("legacy status rows = %+v, want one Starting/wrapper_start/unsettled row", rows)
	}
}

func TestStatusInternal_LegacySerenaStoppedWireReturnsStoppedRow(t *testing.T) {
	in := legacyStoppedSerenaAuthorityJoinInput(t)
	stateDir := t.TempDir()
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	registryPath := filepath.Join(t.TempDir(), "workspaces.yaml")
	previousRegistryPath := defaultRegistryPathFn
	defaultRegistryPathFn = func() (string, error) { return registryPath, nil }
	t.Cleanup(func() { defaultRegistryPathFn = previousRegistryPath })
	registry := NewRegistry(registryPath)
	registry.Workspaces = append([]WorkspaceEntry(nil), in.RegistryRows...)
	if err := registry.Save(); err != nil {
		t.Fatal(err)
	}
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(intentPath, &in.SupervisorIntent); err != nil {
		t.Fatal(err)
	}
	dials := 0
	previousDial := statusInternalDialFn
	statusInternalDialFn = func(context.Context) ([]DaemonStatus, error) {
		dials++
		return cloneDaemonStatusRows(in.StatusRows), nil
	}
	t.Cleanup(func() { statusInternalDialFn = previousDial })
	previousEndpoint := serenaWorkspaceProjectionEndpointFn
	serenaWorkspaceProjectionEndpointFn = func(*API, context.Context) (SerenaClientEndpoint, error) { return in.Endpoint, nil }
	t.Cleanup(func() { serenaWorkspaceProjectionEndpointFn = previousEndpoint })

	rows, err := NewAPI().statusInternal(context.Background())
	if err != nil {
		t.Fatalf("statusInternal stopped legacy wire: %v", err)
	}
	if dials != 1 || len(rows) != 1 {
		t.Fatalf("status IPC dials=%d rows=%+v, want one held row", dials, rows)
	}
	wire, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(wire, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["state"] != "Stopped" || fields["service_state"] != string(ServiceStateStopped) || fields["readiness_stage"] != string(ReadinessStageWrapperStart) || fields["readiness_settled"] != true {
		t.Fatalf("public stopped legacy wire = %s", wire)
	}
}

func TestProjectSerenaWorkspaceSnapshotCurrent_LegacyWireReturnsUnreadyWorkspace(t *testing.T) {
	in := legacySerenaAuthorityJoinInput(t)
	stateDir := t.TempDir()
	t.Cleanup(SetDaemonStateRootForTest(stateDir))
	intentPath, err := DefaultSupervisorIntentPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteSupervisorIntent(intentPath, &in.SupervisorIntent); err != nil {
		t.Fatal(err)
	}
	dials := 0
	previousDial := statusInternalDialFn
	statusInternalDialFn = func(context.Context) ([]DaemonStatus, error) {
		dials++
		return cloneDaemonStatusRows(in.StatusRows), nil
	}
	t.Cleanup(func() { statusInternalDialFn = previousDial })
	previousEndpoint := serenaWorkspaceProjectionEndpointFn
	serenaWorkspaceProjectionEndpointFn = func(*API, context.Context) (SerenaClientEndpoint, error) { return in.Endpoint, nil }
	t.Cleanup(func() { serenaWorkspaceProjectionEndpointFn = previousEndpoint })

	out, err := NewAPI().ProjectSerenaWorkspaceSnapshotCurrent(context.Background(), in.RegistryRows, SerenaWorkspaceProjectionModeSnapshot)
	if err != nil {
		t.Fatalf("current legacy workspace snapshot: %v", err)
	}
	if dials != 1 {
		t.Fatalf("status IPC dials = %d, want one held snapshot", dials)
	}
	if len(out.Workspaces) != 1 || len(out.StatusRows) != 1 || out.Workspaces[0].ServiceState != ServiceStateStarting || out.Workspaces[0].ReadinessStage != ReadinessStageWrapperStart || out.Workspaces[0].ClientEndpoint != "" {
		t.Fatalf("legacy workspace projection = %+v / %+v, want one endpoint-suppressed Starting/wrapper_start row", out.Workspaces, out.StatusRows)
	}
}

func TestStatusInternal_SerenaProjectionPropagatesProxyPortMismatches(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*SerenaWorkspaceProjectionInputV1)
	}{
		{"registry_intent", func(in *SerenaWorkspaceProjectionInputV1) { in.SupervisorIntent.Daemons[0].Port = 9151 }},
		{"intent_status", func(in *SerenaWorkspaceProjectionInputV1) {
			in.StatusRows[0].Port = 9151
			in.StatusRows[0].ReadinessObservation.Port = 9151
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := serenaAuthorityJoinHealthyInput()
			tc.mutate(&in)
			stateDir := t.TempDir()
			t.Cleanup(SetDaemonStateRootForTest(stateDir))
			registryPath := filepath.Join(t.TempDir(), "workspaces.yaml")
			previousRegistryPath := defaultRegistryPathFn
			defaultRegistryPathFn = func() (string, error) { return registryPath, nil }
			t.Cleanup(func() { defaultRegistryPathFn = previousRegistryPath })
			registry := NewRegistry(registryPath)
			registry.Workspaces = append([]WorkspaceEntry(nil), in.RegistryRows...)
			if err := registry.Save(); err != nil {
				t.Fatal(err)
			}
			intentPath, err := DefaultSupervisorIntentPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := WriteSupervisorIntent(intentPath, &in.SupervisorIntent); err != nil {
				t.Fatal(err)
			}
			previousDial := statusInternalDialFn
			statusInternalDialFn = func(context.Context) ([]DaemonStatus, error) { return cloneDaemonStatusRows(in.StatusRows), nil }
			t.Cleanup(func() { statusInternalDialFn = previousDial })
			previousEndpoint := serenaWorkspaceProjectionEndpointFn
			serenaWorkspaceProjectionEndpointFn = func(*API, context.Context) (SerenaClientEndpoint, error) { return in.Endpoint, nil }
			t.Cleanup(func() { serenaWorkspaceProjectionEndpointFn = previousEndpoint })

			_, err = NewAPI().statusInternal(context.Background())
			var mismatch *SerenaWorkspaceStateMismatchError
			if !errors.As(err, &mismatch) || mismatch.Kind != SerenaWorkspaceStateMismatchProxyPort {
				t.Fatalf("status error = %T (%v), want typed proxy_port_mismatch", err, err)
			}
		})
	}
}

// TestSerenaClientReconcile_RewritesToRouterURL_PerClient exercises the REAL
// client adapter shapes (claude-code/codex-cli/cursor/vscode/gemini-cli/
// qwen-cli) via clients.AllClients() over a hermetic HOME, asserting each
// client's serena entry resolves to the constant router endpoint.
func TestSerenaClientReconcile_RewritesToRouterURL_PerClient(t *testing.T) {
	managedEntriesTestHelper(t)
	t.Cleanup(SetClientWriteFallbackForTest()) // %TEMP% HOME fails the prod DACL gate on Windows

	home := t.TempDir()
	// Redirect every adapter's path resolution into the hermetic home.
	sandboxClientConfigHome(t, home)

	// Seed each URL client's config with a legacy serena entry so the
	// rewrite has something to overwrite and Exists() is true.
	seedFile := func(rel, body string) {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	seedFile(".claude.json", `{"mcpServers":{"serena":{"type":"http","url":"http://localhost:9121/mcp"}}}`)
	seedFile(filepath.Join(".codex", "config.toml"), "[mcp_servers.serena]\nurl = \"http://localhost:9121/mcp\"\n")
	seedFile(filepath.Join(".cursor", "mcp.json"), `{"mcpServers":{"serena":{"url":"http://localhost:9121/mcp"}}}`)
	seedFile(filepath.Join(".gemini", "settings.json"), `{"mcpServers":{"serena":{"url":"http://localhost:9121/mcp"}}}`)
	seedFile(filepath.Join(".qwen", "settings.json"), `{"mcpServers":{"serena":{"httpUrl":"http://localhost:9121/mcp"}}}`)
	// vscode resolves via APPDATA on Windows, XDG on Linux — seed both.
	seedFile(filepath.Join("AppData", "Roaming", "Code", "User", "mcp.json"), `{"servers":{"serena":{"url":"http://localhost:9121/mcp"}}}`)
	seedFile(filepath.Join(".config", "Code", "User", "mcp.json"), `{"servers":{"serena":{"url":"http://localhost:9121/mcp"}}}`)

	pp := seedPidport(t, 4242, 9140)

	// Narrow to the URL clients (Antigravity has its own dedicated test).
	urlClients := []string{"claude-code", "codex-cli", "cursor", "vscode", "gemini-cli", "qwen-cli"}
	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:    pp,
		Ping:           okPing,
		VerifyIdentity: okGUIIdentity,
		ClientsInclude: urlClients,
		// Clients: nil → production AllClients() over the hermetic HOME.
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Failed) > 0 {
		t.Fatalf("unexpected failures: %+v", report.Failed)
	}

	want := "http://127.0.0.1:9140/serena/mcp"
	gotApplied := map[string]string{}
	for _, a := range report.Applied {
		gotApplied[a.Client] = a.URL
	}
	for _, c := range urlClients {
		if gotApplied[c] != want {
			t.Errorf("client %s applied URL = %q, want %q", c, gotApplied[c], want)
		}
	}

	// Verify the rewrite landed in each real adapter's config, reading back
	// through the adapter's own GetEntry (its format-specific parse).
	all := clients.AllClients()
	for _, c := range urlClients {
		entry, gerr := all[c].GetEntry("serena")
		if gerr != nil {
			t.Fatalf("GetEntry %s: %v", c, gerr)
		}
		if entry == nil {
			t.Fatalf("client %s: serena entry missing after reconcile", c)
		}
		if entry.URL != want {
			t.Errorf("client %s on-disk serena URL = %q, want %q", c, entry.URL, want)
		}
	}
}

// TestSerenaClientReconcile_Antigravity_RelayUpstreamIsRouter verifies the
// Antigravity stdio-relay entry's upstream points at the router endpoint
// (via the relay --url escape hatch) rather than the legacy 9121 daemon.
func TestSerenaClientReconcile_Antigravity_RelayUpstreamIsRouter(t *testing.T) {
	managedEntriesTestHelper(t)
	t.Cleanup(SetClientWriteFallbackForTest())

	home := t.TempDir()
	sandboxClientConfigHome(t, home)

	// Antigravity config: ~/.gemini/antigravity/mcp_config.json. Seed it so
	// Exists() is true.
	agPath := filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")
	if err := os.MkdirAll(filepath.Dir(agPath), 0o755); err != nil {
		t.Fatalf("mkdir antigravity dir: %v", err)
	}
	if err := os.WriteFile(agPath, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatalf("seed antigravity config: %v", err)
	}

	pp := seedPidport(t, 4242, 9141)
	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:    pp,
		Ping:           okPing,
		VerifyIdentity: okGUIIdentity,
		ClientsInclude: []string{"antigravity"},
		McphubExePath:  filepath.Join(home, "mcphub-test-bin-9121"), // port text in the command path is unrelated
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Failed) > 0 {
		t.Fatalf("unexpected failures: %+v", report.Failed)
	}
	if len(report.Applied) != 1 || report.Applied[0].Client != "antigravity" {
		t.Fatalf("expected one applied antigravity row, got %+v", report.Applied)
	}

	// Verify the persisted relay argv, not unrelated text in the config.
	// The exact --url form excludes the legacy --server/--daemon route.
	raw, err := os.ReadFile(agPath)
	if err != nil {
		t.Fatalf("read antigravity config: %v", err)
	}
	var config struct {
		Servers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatalf("parse antigravity config: %v", err)
	}
	wantURL := "http://127.0.0.1:9141/serena/mcp"
	args := config.Servers["serena"].Args
	if len(args) != 3 || args[0] != "relay" || args[1] != "--url" || args[2] != wantURL {
		t.Errorf("antigravity relay argv = %q, want [relay --url %s]", args, wantURL)
	}

	// And through the adapter's own GetEntry reconstruction.
	all := clients.AllClients()
	entry, gerr := all["antigravity"].GetEntry("serena")
	if gerr != nil {
		t.Fatalf("GetEntry antigravity: %v", gerr)
	}
	if entry == nil || entry.RelayURL != wantURL {
		t.Errorf("antigravity RelayURL = %v, want %q", entry, wantURL)
	}
}

// TestSerenaClientReconcile_RecordsManagedEntryMarker verifies each
// successfully rewritten (client, "serena") tuple is recorded in the
// managed-entries marker (demigrate symmetry).
func TestSerenaClientReconcile_RecordsManagedEntryMarker(t *testing.T) {
	managedEntriesTestHelper(t)

	pp := seedPidport(t, 4242, 9142)
	cs := fakeReconcileClientMap()
	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:    pp,
		Ping:           okPing,
		VerifyIdentity: okGUIIdentity,
		Clients:        cs,
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Applied) == 0 {
		t.Fatalf("expected applied rewrites")
	}
	for _, a := range report.Applied {
		managed, merr := IsManagedEntry(a.Client, "serena")
		if merr != nil {
			t.Fatalf("IsManagedEntry(%s, serena): %v", a.Client, merr)
		}
		if !managed {
			t.Errorf("client %s: (client, serena) tuple not recorded in managed-entries marker", a.Client)
		}
	}
}

// TestSerenaClientReconcile_LegacyEndpointRemovedOnlyAfterRewriteSuccess
// preserves the historical guard name while pinning the corrected class
// invariant. Every supported adapter owns one same-named "serena" entry, so
// the successful conditional rewrite replaces the legacy endpoint in place;
// neither failed nor successful clients may receive a second unjournaled
// RemoveEntry call.
func TestSerenaClientReconcile_LegacyEndpointRemovedOnlyAfterRewriteSuccess(t *testing.T) {
	managedEntriesTestHelper(t)

	pp := seedPidport(t, 4242, 9143)

	// Build a client map where claude-code fails AddEntry and carries a
	// pre-existing legacy entry; the rest succeed.
	cs := fakeReconcileClientMap()
	broken := cs["claude-code"].(*reconcileFakeClient)
	broken.addErr = errors.New("simulated write failure")
	broken.entries["serena"] = clients.MCPEntry{Name: "serena", URL: "http://localhost:9143/mcp"}

	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:    pp,
		Ping:           okPing,
		VerifyIdentity: okGUIIdentity,
		Clients:        cs,
		RemoveLegacy:   true,
		LegacyPort:     9143,
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	// claude-code must appear in Failed, NOT Applied.
	var failedClaude bool
	for _, f := range report.Failed {
		if f.Client == "claude-code" {
			failedClaude = true
		}
	}
	if !failedClaude {
		t.Fatalf("expected claude-code in Failed rows; got %+v", report.Failed)
	}
	for _, a := range report.Applied {
		if a.Client == "claude-code" {
			t.Errorf("claude-code must not be in Applied after a rewrite failure")
		}
	}

	// The failed client must have made NO RemoveEntry call (legacy entry
	// retained) — legacy removal is ordered strictly after rewrite success.
	if broken.removeCalls != 0 {
		t.Errorf("claude-code RemoveEntry called %d times after a FAILED rewrite; legacy endpoint must be retained", broken.removeCalls)
	}
	// And its legacy entry is still present and unchanged.
	cur, _ := broken.GetEntry("serena")
	if cur == nil || cur.URL != "http://localhost:9143/mcp" {
		t.Errorf("claude-code legacy serena entry should be retained as-is; got %v", cur)
	}

	// A succeeding client should be Applied and carry the router URL.
	wantURL := "http://127.0.0.1:9143/serena/mcp"
	cursor := cs["cursor"].(*reconcileFakeClient)
	if got := cursor.entries["serena"].URL; got != wantURL {
		t.Errorf("cursor serena URL = %q, want %q", got, wantURL)
	}
	if cursor.removeCalls != 0 {
		t.Errorf("cursor RemoveEntry called %d times after a successful same-name rewrite; want 0 secondary removals", cursor.removeCalls)
	}
}

// TestSerenaClientReconcile_AppliedRowCarriesBackupPath verifies the reconcile
// threads the per-client backup path onto each Applied row (the surface the
// migrate driver's partial-failure rollback restores from).
func TestSerenaClientReconcile_AppliedRowCarriesBackupPath(t *testing.T) {
	managedEntriesTestHelper(t)

	pp := seedPidport(t, 4242, 9151)
	cs := fakeReconcileClientMap()
	// Give each fake a distinct backup path so the row mapping is unambiguous.
	for name, c := range cs {
		c.(*reconcileFakeClient).backupPath = "/fake/bak-" + name
	}
	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:    pp,
		Ping:           okPing,
		VerifyIdentity: okGUIIdentity,
		Clients:        cs,
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(report.Applied) == 0 {
		t.Fatal("expected applied rewrites")
	}
	for _, a := range report.Applied {
		if a.BackupPath != "/fake/bak-"+a.Client {
			t.Errorf("applied row %s BackupPath = %q, want %q", a.Client, a.BackupPath, "/fake/bak-"+a.Client)
		}
	}
}

func TestSerenaReconcile_PostAttemptHookRunsForSuccessAndFailure(t *testing.T) {
	managedEntriesTestHelper(t)

	success := newReconcileFakeClient("claude-code")
	failure := newReconcileFakeClient("cursor")
	failure.addErr = errors.New("induced add failure")
	clientMap := map[string]clients.Client{
		"claude-code": success,
		"cursor":      failure,
	}
	var prepared []SerenaReconcileAttemptResult
	var finished []SerenaReconcileAttemptResult

	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		Port:           9137,
		Ping:           okPing,
		Clients:        clientMap,
		ClientsInclude: []string{"claude-code", "cursor"},
		OnAttemptPrepared: func(result SerenaReconcileAttemptResult) error {
			prepared = append(prepared, result)
			return nil
		},
		OnAttemptFinished: func(result SerenaReconcileAttemptResult) error {
			finished = append(finished, result)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if len(prepared) != 2 || len(finished) != 2 {
		t.Fatalf("prepared=%d finished=%d, want one of each for both adapter attempts", len(prepared), len(finished))
	}
	finishedByClient := map[string]SerenaReconcileAttemptResult{}
	for _, result := range finished {
		finishedByClient[result.Client] = result
		if result.IntendedFingerprint == "" {
			t.Fatalf("%s finished result omitted intended fingerprint: %+v", result.Client, result)
		}
	}
	if got := finishedByClient["claude-code"]; got.AdapterErr != nil || got.ObservationErr != nil ||
		got.ObservedFingerprint != got.IntendedFingerprint {
		t.Fatalf("successful attempt result does not prove intended state: %+v", got)
	}
	if got := finishedByClient["cursor"]; !errors.Is(got.AdapterErr, failure.addErr) ||
		got.ObservationErr != nil || got.ObservedFingerprint != got.PreFingerprint {
		t.Fatalf("failed attempt result does not prove the pre-state/no-write outcome: %+v", got)
	}
	if len(report.Applied) != 1 || report.Applied[0].Client != "claude-code" {
		t.Fatalf("Applied=%+v, want only claude-code", report.Applied)
	}
	if len(report.Failed) != 1 || report.Failed[0].Client != "cursor" {
		t.Fatalf("Failed=%+v, want only cursor", report.Failed)
	}
}

// TestRestoreSerenaReconcileApplied verifies the partial-failure compensator
// restores every Applied client's serena entry from its recorded backup, skips
// rows without a backup path, reports a missing adapter, and joins per-client
// restore errors (best-effort: one failure does not strand the rest).
func TestRestoreSerenaReconcileApplied(t *testing.T) {
	cc := newReconcileFakeClient("claude-code")
	cursor := newReconcileFakeClient("cursor")
	cursor.restoreErr = errors.New("restore write denied")
	cs := map[string]clients.Client{"claude-code": cc, "cursor": cursor}

	report := &MigrateReport{Applied: []AppliedMigration{
		{Server: "serena", Client: "claude-code", BackupPath: "/bak/claude"},
		{Server: "serena", Client: "cursor", BackupPath: "/bak/cursor"},
		{Server: "serena", Client: "vscode", BackupPath: ""},           // no backup → skipped
		{Server: "serena", Client: "gemini-cli", BackupPath: "/bak/g"}, // no adapter → reported
	}}

	err := RestoreSerenaReconcileApplied(report, cs)
	if err == nil {
		t.Fatal("expected a joined error (cursor restore failure + gemini-cli missing adapter)")
	}
	// claude-code restored from its backup.
	if cc.restoreCalls != 1 || cc.restoreFrom != "/bak/claude" {
		t.Errorf("claude-code restore: calls=%d from=%q, want 1 from /bak/claude", cc.restoreCalls, cc.restoreFrom)
	}
	// cursor attempted (and failed).
	if cursor.restoreCalls != 1 {
		t.Errorf("cursor restore attempts = %d, want 1", cursor.restoreCalls)
	}
	if !strings.Contains(err.Error(), "restore write denied") {
		t.Errorf("joined error should carry the cursor restore failure; got %v", err)
	}
	if !strings.Contains(err.Error(), "gemini-cli") || !strings.Contains(err.Error(), "no adapter") {
		t.Errorf("joined error should report the missing gemini-cli adapter; got %v", err)
	}
	// A nil report is a no-op.
	if e := RestoreSerenaReconcileApplied(nil, cs); e != nil {
		t.Errorf("nil report must be a no-op; got %v", e)
	}
}

// TestRestoreSerenaReconcileApplied_BypassesHubEntryGuard_RestoresLegacyHubBackup
// is the finding #3 regression guard. The migrate abort-rollback restores each
// already-rewritten client from the per-client backup captured BEFORE the
// reconcile rewrote it. For a normal pre-cutover serena client, that backup IS
// the legacy hub entry — a loopback http://localhost:9121/mcp URL for URL
// clients, or the `mcphub relay` form for Antigravity. The plain
// RestoreEntryFromBackup REFUSES those (ErrBackupEntryAlreadyMigrated, the
// demigrate guard), which would make the rollback FAIL and strand the rewritten
// clients on /serena/mcp even though the migration aborted. This test asserts
// RestoreSerenaReconcileApplied (which uses the guard-bypassing rollback
// variant) SUCCEEDS through the REAL adapters and the live configs are back on
// their legacy hub form.
func TestRestoreSerenaReconcileApplied_BypassesHubEntryGuard_RestoresLegacyHubBackup(t *testing.T) {
	t.Cleanup(SetClientWriteFallbackForTest()) // %TEMP% HOME fails the prod DACL gate on Windows

	home := t.TempDir()
	sandboxClientConfigHome(t, home)

	writeFile := func(rel, body string) string {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
		return p
	}

	const routerURL = "http://127.0.0.1:9140/serena/mcp"
	const legacyURL = "http://localhost:9121/mcp"

	// claude-code: live config is post-reconcile (router URL); the backup
	// captured pre-reconcile is the LEGACY HUB entry (loopback 9121, no
	// command) — exactly the shape RestoreEntryFromBackup refuses.
	ccLive := writeFile(".claude.json",
		`{"mcpServers":{"serena":{"type":"http","url":"`+routerURL+`"}}}`)
	ccBackup := ccLive + ".bak-mcp-local-hub-20260101-000000"
	if err := os.WriteFile(ccBackup,
		[]byte(`{"mcpServers":{"serena":{"type":"http","url":"`+legacyURL+`"}}}`), 0o600); err != nil {
		t.Fatalf("write claude-code backup: %v", err)
	}

	// antigravity: live config is post-reconcile (relay --url <router>); the
	// backup captured pre-reconcile is the LEGACY RELAY entry (command=mcphub,
	// args[0]="relay", manifest-lookup --server/--daemon form pointing at the
	// legacy 9121 daemon) — hub-relay shaped, also refused by the guard.
	// The relay command path is a forward-slash literal (valid JSON, valid
	// mcphub basename for IsMcphubBinary); its actual value is irrelevant to
	// the guard, which keys off the basename + args[0]=="relay".
	const relayCmd = "C:/mcphub.exe"
	agLive := writeFile(filepath.Join(".gemini", "antigravity", "mcp_config.json"),
		`{"mcpServers":{"serena":{"command":"`+relayCmd+`","args":["relay","--url","`+routerURL+`"]}}}`)
	agBackup := agLive + ".bak-mcp-local-hub-20260101-000000"
	if err := os.WriteFile(agBackup,
		[]byte(`{"mcpServers":{"serena":{"command":"`+relayCmd+`","args":["relay","--server","serena","--daemon","claude"]}}}`), 0o600); err != nil {
		t.Fatalf("write antigravity backup: %v", err)
	}

	report := &MigrateReport{Applied: []AppliedMigration{
		{Server: "serena", Client: "claude-code", URL: routerURL, BackupPath: ccBackup},
		{Server: "serena", Client: "antigravity", URL: routerURL, BackupPath: agBackup},
	}}

	// Sanity guard: the PLAIN restore MUST refuse these backups — otherwise the
	// test would pass vacuously even if the rollback used the wrong (guarded)
	// path. This pins the bug the bypass exists to dodge.
	all := clients.AllClients()
	if err := all["claude-code"].RestoreEntryFromBackup(ccBackup, "serena"); !errors.Is(err, clients.ErrBackupEntryAlreadyMigrated) {
		t.Fatalf("precondition: plain RestoreEntryFromBackup on a legacy-9121 hub backup must refuse with ErrBackupEntryAlreadyMigrated, got %v", err)
	}
	if err := all["antigravity"].RestoreEntryFromBackup(agBackup, "serena"); !errors.Is(err, clients.ErrBackupEntryAlreadyMigrated) {
		t.Fatalf("precondition: plain RestoreEntryFromBackup on a legacy relay backup must refuse with ErrBackupEntryAlreadyMigrated, got %v", err)
	}
	// Re-write the live configs to the post-reconcile shape (the precondition's
	// refusal left them untouched, but be explicit so the assertions below test
	// the rollback in isolation).
	if err := os.WriteFile(ccLive, []byte(`{"mcpServers":{"serena":{"type":"http","url":"`+routerURL+`"}}}`), 0o600); err != nil {
		t.Fatalf("rewrite claude-code live: %v", err)
	}

	// The rollback restore MUST succeed (guard bypassed) and put both clients
	// back on their legacy hub form.
	if err := RestoreSerenaReconcileApplied(report, clients.AllClients()); err != nil {
		t.Fatalf("RestoreSerenaReconcileApplied must succeed via the guard-bypassing rollback restore, got: %v", err)
	}

	// claude-code is back on the legacy 9121 URL.
	ccEntry, err := clients.AllClients()["claude-code"].GetEntry("serena")
	if err != nil {
		t.Fatalf("GetEntry claude-code: %v", err)
	}
	if ccEntry == nil || ccEntry.URL != legacyURL {
		t.Errorf("claude-code serena entry = %v, want legacy URL %q after rollback", ccEntry, legacyURL)
	}

	// antigravity is back on the legacy manifest-lookup relay (--server/--daemon),
	// NOT the router --url form.
	agRaw, err := os.ReadFile(agLive)
	if err != nil {
		t.Fatalf("read antigravity live: %v", err)
	}
	ags := string(agRaw)
	if !strings.Contains(ags, "--server") || !strings.Contains(ags, "--daemon") {
		t.Errorf("antigravity relay should be back on the legacy --server/--daemon form after rollback; got:\n%s", ags)
	}
	if strings.Contains(ags, "--url") {
		t.Errorf("antigravity relay should NOT carry the router --url form after rollback; got:\n%s", ags)
	}
}

func TestMCPFrontV3_SerenaCASRestoresLegacyHubBackupAndRefusesConcurrentEdit(t *testing.T) {
	t.Cleanup(SetClientWriteFallbackForTest())

	home := t.TempDir()
	sandboxClientConfigHome(t, home)
	configPath := filepath.Join(home, ".claude.json")
	const routerURL = "http://127.0.0.1:9137/serena/mcp"
	const legacyURL = "http://localhost:9121/mcp"
	writeConfig := func(url string) {
		t.Helper()
		if err := os.WriteFile(configPath,
			[]byte(`{"mcpServers":{"serena":{"type":"http","url":"`+url+`"}}}`), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
	}
	writeConfig(routerURL)
	backupPath := configPath + ".pinned"
	if err := os.WriteFile(backupPath,
		[]byte(`{"mcpServers":{"serena":{"type":"http","url":"`+legacyURL+`"}}}`), 0o600); err != nil {
		t.Fatalf("write pinned backup: %v", err)
	}

	all := clients.AllClients()
	expected, err := SerenaClientEntryFingerprint("claude-code", all)
	if err != nil || expected == "" {
		t.Fatalf("fingerprint router entry: fingerprint=%q err=%v", expected, err)
	}
	baselineBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read pinned backup: %v", err)
	}
	request := []SerenaOwnedRestoreRequest{{
		Client: "claude-code", BaselineBytes: baselineBytes,
		ExpectedAppliedFingerprint: expected, BaselinePresent: true,
	}}
	if err := os.WriteFile(backupPath, []byte(`{"mcpServers":{"serena":{"url":"https://replaced.example/mcp"}}}`), 0o600); err != nil {
		t.Fatalf("replace pinned pathname after bytes load: %v", err)
	}
	results, restoreErr := RestoreSerenaReconcileAppliedOwned(
		request, all)
	if restoreErr != nil {
		t.Fatalf("owned restore: %v", restoreErr)
	}
	if len(results) != 1 || results[0].Status != SerenaOwnedRestoreRestored {
		t.Fatalf("owned restore results=%+v, want restored", results)
	}
	entry, getErr := all["claude-code"].GetEntry("serena")
	if getErr != nil || entry == nil || entry.URL != legacyURL {
		t.Fatalf("legacy snapshot not restored: entry=%+v err=%v", entry, getErr)
	}

	const operatorURL = "https://operator.example/serena/mcp"
	writeConfig(operatorURL)
	results, restoreErr = RestoreSerenaReconcileAppliedOwned(
		request, clients.AllClients())
	if restoreErr != nil {
		t.Fatalf("a compare conflict is a classified row, not an infrastructure error: %v", restoreErr)
	}
	if len(results) != 1 || results[0].Status != SerenaOwnedRestoreConflict {
		t.Fatalf("owned restore results=%+v, want skipped-conflict", results)
	}
	entry, getErr = clients.AllClients()["claude-code"].GetEntry("serena")
	if getErr != nil || entry == nil || entry.URL != operatorURL {
		t.Fatalf("owned restore overwrote the operator edit: entry=%+v err=%v", entry, getErr)
	}
}

func TestMCPFrontV3_SerenaAbsentBaselineUsesOwnedRemove(t *testing.T) {
	t.Cleanup(SetClientWriteFallbackForTest())
	home := t.TempDir()
	sandboxClientConfigHome(t, home)
	configPath := filepath.Join(home, ".claude.json")
	const routerURL = "http://127.0.0.1:9137/serena/mcp"
	writeConfig := func(url string) {
		t.Helper()
		if err := os.WriteFile(configPath,
			[]byte(`{"mcpServers":{"serena":{"type":"http","url":"`+url+`"}}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeConfig(routerURL)
	all := clients.AllClients()
	expected, err := SerenaClientEntryFingerprint("claude-code", all)
	if err != nil || expected == "" {
		t.Fatalf("fingerprint router entry: fingerprint=%q err=%v", expected, err)
	}
	request := []SerenaOwnedRestoreRequest{{
		Client: "claude-code", ExpectedAppliedFingerprint: expected, BaselinePresent: false,
	}}
	results, restoreErr := RestoreSerenaReconcileAppliedOwned(request, all)
	if restoreErr != nil || len(results) != 1 || results[0].Status != SerenaOwnedRestoreRestored {
		t.Fatalf("absent-baseline remove: results=%+v err=%v", results, restoreErr)
	}
	if entry, getErr := all["claude-code"].GetEntry("serena"); getErr != nil || entry != nil {
		t.Fatalf("owned remove left entry=%+v err=%v", entry, getErr)
	}

	const operatorURL = "https://operator.example/serena/mcp"
	writeConfig(operatorURL)
	results, restoreErr = RestoreSerenaReconcileAppliedOwned(request, clients.AllClients())
	if restoreErr != nil || len(results) != 1 || results[0].Status != SerenaOwnedRestoreConflict {
		t.Fatalf("replacement conflict: results=%+v err=%v", results, restoreErr)
	}
	if entry, getErr := clients.AllClients()["claude-code"].GetEntry("serena"); getErr != nil || entry == nil || entry.URL != operatorURL {
		t.Fatalf("owned remove overwrote replacement: entry=%+v err=%v", entry, getErr)
	}
}

// TestSerenaClientReconcile_DoesNotTouchG4Resolver structurally asserts the
// reconcile implementation does not invoke the G4 hub-resolver path — serena
// routing flows ONLY through the registry-driven /serena/mcp router (design
// claim #8). manifestHasScheduledDaemon lives in package cli (unexported, so
// package api literally cannot reference it); BuildResolverSnapshotFromManifests
// and ResolverSnapshot live in package api, so we parse this phase's source
// file and walk its AST, inspecting only real identifier references (NOT
// comment text) so the doc comment that explains "we do NOT use these" cannot
// trip the assertion.
func TestSerenaClientReconcile_DoesNotTouchG4Resolver(t *testing.T) {
	fset := token.NewFileSet()
	// Parse WITHOUT parser.ParseComments so comment text is not part of the
	// AST; only code identifiers are walked below.
	file, err := parser.ParseFile(fset, "serena_client_reconcile.go", nil, 0)
	if err != nil {
		t.Fatalf("parse reconcile source: %v", err)
	}
	banned := map[string]bool{
		"BuildResolverSnapshotFromManifests": true,
		"manifestHasScheduledDaemon":         true,
		"ResolverSnapshot":                   true,
	}
	ast.Inspect(file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		if banned[id.Name] {
			t.Errorf("serena_client_reconcile.go references G4 resolver symbol %q in code; serena routing must flow only through the /serena/mcp router (design claim #8)", id.Name)
		}
		return true
	})
	// Belt-and-suspenders: the reconcile must not import the resolver's
	// surrounding file by name either. Imports are explicit in the AST; assert
	// no import path mentions the resolver. (All these symbols are in-package,
	// so there is no separate import to catch today — this guards a future
	// refactor that might move the resolver to a sub-package.)
	for _, imp := range file.Imports {
		if strings.Contains(imp.Path.Value, "hub_mcp_resolver") || strings.Contains(imp.Path.Value, "resolver") {
			t.Errorf("serena_client_reconcile.go imports a resolver path %s; serena routing must flow only through the /serena/mcp router", imp.Path.Value)
		}
	}
}

func TestSerenaReconcileAppliedReleaseUnconfirmedRecordsActualChangeAndSkipsUnsafeRestore(t *testing.T) {
	t.Setenv("LOCALAPPDATA", t.TempDir())
	induced := errors.New("induced serena add release failure")
	client := newReconcileFakeClient("codex-cli")
	client.addErr = induced
	client.addAppliesOnErr = true

	report, err := ReconcileSerenaClientsToRouter(context.Background(), SerenaReconcileOpts{
		PidportPath:            seedPidport(t, 100, 9125),
		VerifyIdentity:         okGUIIdentity,
		Ping:                   okPing,
		Clients:                map[string]clients.Client{"codex-cli": client},
		ClientsInclude:         []string{"codex-cli"},
		RemoveLegacy:           true,
		classifyClientMutation: classifyAPITestAppliedRelease(induced),
	})
	if err != nil {
		t.Fatalf("ReconcileSerenaClientsToRouter: %v", err)
	}
	if len(report.Applied) != 1 || len(report.Failed) != 1 || !report.Applied[0].restoreUnsafe {
		t.Fatalf("report = %+v, want actual applied row marked unsafe-to-restore plus lifecycle failure", report)
	}
	if got := report.Failed[0].Reason; got != MigrationFailureLockReleaseUnconfirmed {
		t.Fatalf("safe failure reason = %v, want unconfirmed lock release", got)
	}
	if client.removeCalls != 0 {
		t.Fatalf("RemoveEntry calls = %d, want 0 after applied-release add", client.removeCalls)
	}
	restoreErr := restoreSerenaReconcileAppliedWithClassifier(report, map[string]clients.Client{"codex-cli": client}, classifyAPITestAppliedRelease(induced))
	if restoreErr == nil || !strings.Contains(restoreErr.Error(), "prior mutation was applied") {
		t.Fatalf("restore error = %v, want explicit unsafe-leaf skip", restoreErr)
	}
	if client.restoreCalls != 0 {
		t.Fatalf("restore calls = %d, want 0 for poisoned leaf", client.restoreCalls)
	}
}

func TestRestoreSerenaReconcileAppliedConsumesAppliedReleaseAndContinuesIndependentClient(t *testing.T) {
	induced := errors.New("induced restore release failure")
	first := newReconcileFakeClient("codex-cli")
	first.restoreErr = induced
	second := newReconcileFakeClient("claude-code")
	report := &MigrateReport{Applied: []AppliedMigration{
		{Server: serenaEntryName, Client: "codex-cli", BackupPath: "/fake/codex.bak"},
		{Server: serenaEntryName, Client: "claude-code", BackupPath: "/fake/claude.bak"},
	}}

	err := restoreSerenaReconcileAppliedWithClassifier(
		report,
		map[string]clients.Client{"codex-cli": first, "claude-code": second},
		classifyAPITestAppliedRelease(induced),
	)
	if err == nil || !strings.Contains(err.Error(), "applied; lock release unconfirmed") {
		t.Fatalf("restore error = %v", err)
	}
	if first.restoreCalls != 1 || second.restoreCalls != 1 {
		t.Fatalf("restore calls first=%d second=%d, want 1/1 across independent leaves", first.restoreCalls, second.restoreCalls)
	}
}
