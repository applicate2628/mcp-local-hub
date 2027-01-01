// internal/gui/scan.go
package gui

import (
	"encoding/json"
	"log"
	"net/http"

	"mcp-local-hub/internal/api"
	"mcp-local-hub/internal/mcproute"
)

func registerScanRoutes(s *Server) {
	s.mux.HandleFunc("/api/scan", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		result, err := s.scanner.Scan()
		if err != nil {
			writeAPIErrorRedacted(w, err, http.StatusInternalServerError, "SCAN_FAILED", "/api/scan")
			return
		}
		result = sanitizeScanResult(result)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	}))

	// /api/client-capabilities exposes the backend's per-client capability
	// map (scannable / direct_installable / remote_http_capable) WITHOUT
	// running a full scan, so the Catalog can derive its direct-install client
	// choices (direct_installable) from the same single owner the Servers
	// matrix consumes via the scan result. The body is the static
	// api.ClientCapabilities() projection of clientScanners() + IsRelayStdio
	// + remoteHTTPCapableClients + AdoptSupportedClients — no host I/O, no
	// caching concern.
	s.mux.HandleFunc("/api/client-capabilities", s.requireSameOrigin(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(api.ClientCapabilities())
	}))
}

// sanitizeScanResult deep-copies a scan result and NILs every Raw config blob
// before serialization, so no client-config internals reach the wire. Raw is a
// field of api.ClientEntry, which appears in EVERY map[string]api.ClientEntry
// on api.ScanEntry — currently both ClientPresence AND LegacyConflict (the
// stdio donor row classifyLSPEntries moves into a hub row, scan.go). Earlier
// this only stripped ClientPresence, so a LegacyConflict entry's Raw leaked
// (codex finding 2). Stripping both is ADDITIVE: the global /api/scan that also
// calls this strips strictly more Raw, which is the intended posture; the only
// observable change is that a previously-leaking LegacyConflict.Raw is now nil
// on the wire. If a new Raw-bearing map[string]api.ClientEntry field is ever
// added to api.ScanEntry, it must be cleared here too.
func sanitizeScanResult(in *api.ScanResult) *api.ScanResult {
	if in == nil {
		return nil
	}
	out := *in
	out.Entries = make([]api.ScanEntry, len(in.Entries))
	for i, entry := range in.Entries {
		entryCopy := entry
		entryCopy.ClientPresence = stripClientEntryRaw(entry.ClientPresence)
		entryCopy.LegacyConflict = stripClientEntryRaw(entry.LegacyConflict)
		out.Entries[i] = entryCopy
	}
	return &out
}

// stripClientEntryRaw returns a copy of a client-entry map with every entry's
// Raw config blob nil'd. A nil input returns nil (preserving the omitempty
// shape of LegacyConflict — an absent field stays absent on the wire rather
// than becoming an empty object).
func stripClientEntryRaw(in map[string]api.ClientEntry) map[string]api.ClientEntry {
	if in == nil {
		return nil
	}
	out := make(map[string]api.ClientEntry, len(in))
	for client, clientEntry := range in {
		clientEntry.Raw = nil
		out[client] = clientEntry
	}
	return out
}

func writeAPIError(w http.ResponseWriter, err error, status int, code string) {
	mcproute.WriteAPIError(w, err, status, code)
}

// writeAPIErrorRedacted is the leak-safe sibling of writeAPIError for
// 500-class sites whose err may wrap an *os.PathError embedding the
// operator's absolute home path (C:\Users\<name>\...), which on
// corp-managed hosts reveals the AD username (G16 P2). It centralizes the
// log-server-side + stable-opaque-client-message pattern the manifest.go
// and marketplace_install.go handlers already apply inline:
//
//   - The raw err (with logCtx for routing) is written to the server log
//     so operators can still diagnose from the host.
//   - The client receives ONLY the stable, code-keyed `code` and a fixed
//     generic "internal error" message — never err.Error().
//
// logCtx is the route/operation tag (e.g. "/api/demigrate") prepended to
// the server-side log line so the leaky error stays diagnosable without
// reaching the wire. Use this instead of writeAPIError at any 500-class
// site that forwards a backend error which may carry a filesystem path.
func writeAPIErrorRedacted(w http.ResponseWriter, err error, status int, code string, logCtx string) {
	writeAPIErrorRedactedFields(w, err, status, code, logCtx, nil)
}

// redactedAPIErrorHint projects an adapter's typed, fixed diagnostic. The
// redacted writer provides no backend error or other private data to the hint.
type redactedAPIErrorHint interface {
	redactedField() (key, value string)
}

// writeAPIErrorRedactedFields preserves the opaque error envelope while
// allowing typed public facts and an optional adapter hint.
func writeAPIErrorRedactedFields(w http.ResponseWriter, err error, status int, code string, logCtx string, fields map[string]bool, hints ...redactedAPIErrorHint) {
	log.Printf("%s: %v", logCtx, err)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := make(map[string]any, len(fields)+2)
	for key, value := range fields {
		body[key] = value
	}
	if len(hints) == 1 && hints[0] != nil {
		key, value := hints[0].redactedField()
		if _, exists := body[key]; !exists && key != "" && value != "" {
			body[key] = value
		}
	}
	// Fixed redacted fields win even if another field uses a reserved key.
	body["error"] = "internal error"
	body["code"] = code
	_ = json.NewEncoder(w).Encode(body)
}
