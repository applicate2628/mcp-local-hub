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
	if _, err := NewRequestIDKey(id); err == nil {
		t.Fatal("hub canonical bound was not retained")
	}
}

func TestCheckRPCReplyDistinguishesMatchedMalformedEnvelope(t *testing.T) {
	key := []byte("1")
	matched := []byte(`{"jsonrpc":"2.0","id":1}`)
	foreign := []byte(`{"jsonrpc":"2.0","id":2}`)
	valid := []byte(`{"jsonrpc":"2.0","id":1,"result":{}}`)
	if err := CheckRPCReply(matched, key); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("diagnostic lost for matched malformed frame: %v", err)
	}
	if !errors.Is(CheckRPCReply(foreign, key), ErrRPCResponseUnpaired) || CheckRPCReply(valid, key) != nil {
		t.Fatal("reply owner was not checked")
	}
}
