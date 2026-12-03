package daemon

import (
	"bytes"
	"mcp-local-hub/internal/mcpcompat"
	"strings"
	"testing"
)

func TestRelayMatchedPOSTSSEPreservesControlFrames(t *testing.T) {
	want, err := mcpcompat.NewRequestIDKey([]byte("1"))
	if err != nil {
		t.Fatal(err)
	}
	input := "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"peer/request\"}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":\"1\",\"result\":{\"other\":true}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1.0,\"result\":{\"right\":true}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"duplicate\":true}}\n\n"
	var buf bytes.Buffer
	relay := HTTPToStdioRelay{Stdout: &buf}
	ok, err := relay.pipeMatchedPOSTSSE(t.Context(), strings.NewReader(input), want, func(payload []byte, _ bool) error {
		return relay.writeLine(payload)
	})
	s := buf.String()
	if !ok || err != nil || strings.Count(s, "\n") != 3 || !strings.Contains(s, "right") || !strings.Contains(s, "peer/request") || !strings.Contains(s, "notifications/progress") || strings.Contains(s, "other") || strings.Contains(s, "duplicate") {
		t.Fatalf("wrong request-scoped stream: %v %v %s", ok, err, s)
	}
}
