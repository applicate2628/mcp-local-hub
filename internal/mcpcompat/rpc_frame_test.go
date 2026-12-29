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

func TestInspectRPCAdmissionFrameUsesUniqueExactMembers(t *testing.T) {
	const nearLimit = (1 << 20) - 1
	const prefix = "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":\""
	const suffix = "\"}"
	longID := "\"" + strings.Repeat("x", nearLimit-len(prefix)-len(suffix)) + "\""
	large := prefix + longID[1:len(longID)-1] + suffix
	for _, tc := range []struct {
		name string
		raw  string
		kind RPCFrameKind
		id   string
		err  error
	}{
		{name: "exact id first", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":65,\"ID\":1}", kind: RPCRequest, id: "65"},
		{name: "exact id last", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"ID\":1,\"id\":65}", kind: RPCRequest, id: "65"},
		{name: "decoded exact key", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"i\\u0064\":\"\\u0061\",\"ID\":1}", kind: RPCRequest, id: "\"\\u0061\""},
		{name: "uppercase id alone is one-way", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"ID\":1}", kind: RPCNotification},
		{name: "uppercase reply id is unpaired", raw: "{\"jsonrpc\":\"2.0\",\"ID\":1,\"result\":{}}", err: ErrRPCResponseUnpaired},
		{name: "id with no method or payload", raw: "{\"jsonrpc\":\"2.0\",\"id\":1}", id: "1", err: errRPCMissingPayload},
		{name: "duplicate id", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":65,\"id\":1}", err: ErrRPCResponseUnpaired},
		{name: "duplicate decoded id", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":65,\"i\\u0064\":1}", err: ErrRPCResponseUnpaired},
		{name: "case alias for method", raw: "{\"jsonrpc\":\"2.0\",\"Method\":\"tools/list\",\"id\":65}", id: "65", err: errRPCMissingPayload},
		{name: "case alias for version", raw: "{\"JSONRPC\":\"2.0\",\"method\":\"tools/list\",\"id\":65}", err: ErrRPCResponseUnpaired},
		{name: "mixed case extensions", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":65,\"Method\":1,\"JsonRpc\":1,\"Result\":{},\"x\":1,\"x\":{\"id\":1,\"id\":2}}", kind: RPCRequest, id: "65"},
		{name: "null id is unpaired", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":null}", err: ErrRPCResponseUnpaired},
		{name: "exact reply", raw: "{\"result\":{},\"id\":65,\"jsonrpc\":\"2.0\"}", kind: RPCReply, id: "65"},
		{name: "raw near transport limit", raw: large, kind: RPCRequest, id: longID},
		{name: "unbounded raw numeric syntax", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":1e1048577}", kind: RPCRequest, id: "1e1048577"},
		{name: "trailing frame", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"tools/list\",\"id\":65} {}", err: ErrRPCResponseUnpaired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := InspectRPCAdmissionFrame([]byte(tc.raw))
			kind, id := frame.Kind, frame.ID
			if kind != tc.kind || !errors.Is(err, tc.err) {
				t.Fatalf("kind=%v err=%v, want kind=%v err=%v", kind, err, tc.kind, tc.err)
			}
			if len(id) != len(tc.id) {
				t.Fatalf("raw id size=%d, want %d", len(id), len(tc.id))
			}
			if string(id) != tc.id {
				t.Fatalf("raw id bytes changed (length %d)", len(id))
			}
		})
	}
}

func TestCheckRPCReplyRetainsCompatibilityFieldSpelling(t *testing.T) {
	raw := []byte("{\"JSONRPC\":\"2.0\",\"ID\":65,\"RESULT\":{}}")
	if err := CheckRPCReply(raw, []byte("65")); err != nil {
		t.Fatalf("legacy reply compatibility changed: %v", err)
	}
}

func TestRPCAdmissionFramePreservesExactPOSTMetadata(t *testing.T) {
	raw := []byte("{\"id\":65,\"ID\":1,\"jsonrpc\":\"2.0\",\"method\":\"ping\",\"result\":{}}")
	frame, err := InspectRPCAdmissionFrame(raw)
	if !errors.Is(err, ErrRPCResponseUnpaired) || frame.Kind != RPCUnknown || frame.Method != "ping" || string(frame.ID) != "65" {
		t.Fatalf("admission = %+v %v, want exact POST metadata without overload eligibility", frame, err)
	}
	if kind, id, err := InspectRPCFrame(raw); kind != RPCUnknown || id != nil || !errors.Is(err, ErrRPCResponseUnpaired) {
		t.Fatalf("legacy inspection = %v %q %v, want malformed envelope without ID", kind, id, err)
	}
}

func TestRPCAdmissionFrameDoesNotOwnInvalidUTF8(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{name: "id", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"ping\",\"id\":\"\xff\"}"},
		{name: "key", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"ping\",\"id\":65,\"\xff\":0}"},
		{name: "method", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"pi\xffng\",\"id\":65}"},
		{name: "ignored value", raw: "{\"jsonrpc\":\"2.0\",\"method\":\"ping\",\"id\":65,\"extra\":{\"value\":\"\xff\"}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame, err := InspectRPCAdmissionFrame([]byte(tc.raw))
			if !errors.Is(err, ErrRPCResponseUnpaired) || frame.Kind != RPCUnknown || frame.ID != nil || frame.Method != "" {
				t.Fatalf("admission = %+v %v, want unpaired frame without metadata", frame, err)
			}
		})
	}
}
