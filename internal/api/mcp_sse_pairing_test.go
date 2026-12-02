package api

import (
	"mcp-local-hub/internal/mcpcompat"
	"strings"
	"testing"
)

func TestReadMatchedSSEResponseSkipsOtherRequestTraffic(t *testing.T) {
	want, err := mcpcompat.NewRequestIDKey([]byte("9007199254740993"))
	if err != nil {
		t.Fatal(err)
	}
	input := "data: {\"jsonrpc\":\"2.0\",\"id\":9007199254740992,\"result\":{\"other\":true}}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":9007199254740993,\"method\":\"peer/request\"}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\"}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":9007199254740993,\"result\":{\"right\":true}}\n\n"
	raw, err := readMatchedSSEResponse(strings.NewReader(input), 4096, want)
	if err != nil || !strings.Contains(string(raw), "right") {
		t.Fatal(string(raw), err)
	}
}
