package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRelayDoesNotPublishForeignReplyToOrdinaryPOST(t *testing.T) {
	f := newFakeServer(t)
	f.onPOST = func(_ []byte, _ string) (int, string, []byte) {
		return http.StatusOK, "application/json", []byte("{\"jsonrpc\":\"2.0\",\"id\":9007199254740992,\"result\":{\"data\":\"other\"}}")
	}
	s := httptest.NewServer(f.handler())
	defer s.Close()
	var out, diagnostics bytes.Buffer
	r := &HTTPToStdioRelay{URL: s.URL, HTTPClient: s.Client(), Stdout: &out, Stderr: &diagnostics}
	r.handlePOST(t.Context(), []byte("{\"jsonrpc\":\"2.0\",\"id\":9007199254740993,\"method\":\"tools/call\"}"))
	line := strings.TrimSpace(out.String())
	var env struct {
		ID     json.RawMessage
		Result json.RawMessage
		Error  json.RawMessage
	}
	if err := json.Unmarshal([]byte(line), &env); err != nil || string(env.ID) != "9007199254740993" || len(env.Result) != 0 || len(env.Error) == 0 {
		t.Fatalf("foreign reply leaked or original had no protocol failure: %s (decode %v)", line, err)
	}
	if f.postCount.Load() != 1 {
		t.Fatal("response mismatch retried provider command")
	}
}
