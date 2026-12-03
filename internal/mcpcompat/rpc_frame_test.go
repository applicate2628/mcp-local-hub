package mcpcompat

import (
	"errors"
	"strings"
	"testing"
)

func TestInspectRPCFrameLeavesNumericPolicyToOwner(t *testing.T) {
	raw := []byte(`{"jsonrpc":"2.0","id":1e1048577,"result":{}}`)
	kind, id, err := InspectRPCFrame(raw)
	if kind != RPCReply || string(id) != "1e1048577" || err != nil {
		t.Fatalf("frame shape altered raw ID: %v %q %v", kind, id, err)
	}
	kind, _, err = ClassifyRPCFrame(raw)
	if kind != RPCUnknown || !errors.Is(err, ErrRPCResponseUnpaired) {
		t.Fatalf("canonical bound not retained: %v %v", kind, err)
	}
}

func TestCheckRPCReplyDistinguishesMatchedMalformedEnvelope(t *testing.T) {
	key, err := NewRequestIDKey([]byte("1"))
	if err != nil {
		t.Fatal(err)
	}
	matched := []byte(`{"jsonrpc":"2.0","id":1}`)
	foreign := []byte(`{"jsonrpc":"2.0","id":2}`)
	valid := []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	if err = CheckRPCReply(matched, key); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("diagnostic lost for matched malformed frame: %v", err)
	}
	if !errors.Is(CheckRPCReply(foreign, key), ErrRPCResponseUnpaired) || !MatchesRPCReply(valid, key) {
		t.Fatal("reply owner was not checked")
	}
}
