package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHubDoesNotRewriteForeignRPCReply(t *testing.T) {
	d := newStubDaemon(t, "bound-id")
	sess := sessionWithParticipants(t, d)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := AggregateInitialize(ctx, sess, json.RawMessage("1")); err != nil {
		t.Fatal(err)
	}
	if _, err := AggregateToolsList(ctx, sess, json.RawMessage("7"), ""); err != nil {
		t.Fatal(err)
	}
	resetResolverForTest(t)
	snap := &ResolverSnapshot{Gen: 1, Bindings: map[string][]canonicalDaemonRef{"claude-code": sess.IntendedParticipants}}
	sess.SnapshotAtInit = snap
	publishOrdinaryHubTestSnapshot(snap)
	d.onCall = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":\"not-the-request\",\"result\":{\"data\":\"other\"}}"))
	}
	resp, err := AggregateToolsCall(ctx, sess, json.RawMessage("9007199254740993"), json.RawMessage("{\"name\":\"srv1__read\",\"arguments\":{}}"))
	if strings.Contains(string(resp), "\"data\":\"other\"") {
		t.Fatalf("unmatched result was emitted: %s", resp)
	}
	var envelope struct {
		Error  json.RawMessage
		Result json.RawMessage
	}
	if err == nil && (json.Unmarshal(resp, &envelope) != nil || len(envelope.Error) == 0 || len(envelope.Result) != 0) {
		t.Fatalf("expected a scoped protocol failure, got %s", resp)
	}
	if d.callCount.Load() != 1 || sess.InFlightCount() != 0 {
		t.Fatal("correlation failure retried or left pending")
	}
}
