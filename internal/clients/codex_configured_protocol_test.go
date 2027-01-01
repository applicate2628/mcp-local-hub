package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"mcp-local-hub/internal/process"
)

func TestConfiguredReadSequenceGatesInputAndBindsCapturedReply(t *testing.T) {
	root := filepath.Join(t.TempDir(), "selected")
	sequence, err := newCodexConfiguredReadSequence(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	initialize, done, err := sequence.Advance(ctx, nil, false)
	if err != nil || done || bytes.Contains(initialize, []byte("config/read")) {
		t.Fatal("read was emitted before initialize succeeded")
	}
	var initial map[string]json.RawMessage
	if json.Unmarshal(initialize, &initial) != nil || string(initial["id"]) != "0" || string(initial["method"]) != `"initialize"` {
		t.Fatal("initialize request invalid")
	}
	initializeReply := []byte("{\"id\":0,\"result\":{}}\n")
	next, done, err := sequence.Advance(ctx, initializeReply[:7], false)
	if err != nil || done || len(next) != 0 {
		t.Fatal("partial initialize response admitted read")
	}
	next, done, err = sequence.Advance(ctx, initializeReply[7:], false)
	if err != nil || done || !bytes.Contains(next, []byte(`"initialized"`)) || !bytes.Contains(next, []byte(`"config/read"`)) || sequence.inputLimit != len(initialize)+len(next) {
		t.Fatal("bounded followup did not follow initialize")
	}
	decoder := json.NewDecoder(bytes.NewReader(next))
	var notification, read map[string]json.RawMessage
	if decoder.Decode(&notification) != nil || decoder.Decode(&read) != nil {
		t.Fatal("native followup framing invalid")
	}
	var params struct {
		CWD           string `json:"cwd"`
		IncludeLayers bool   `json:"includeLayers"`
	}
	if json.Unmarshal(read["params"], &params) != nil || params.CWD != root || !params.IncludeLayers {
		t.Fatal("read omitted the selected context")
	}
	readReply := []byte("{\"id\":1,\"result\":{\"config\":{},\"origins\":{},\"layers\":[]}}\n")
	next, done, err = sequence.Advance(ctx, readReply[:13], false)
	if err != nil || done || len(next) != 0 {
		t.Fatal("partial matching read was treated as complete")
	}
	if _, done, err = sequence.Advance(ctx, readReply[13:], false); err != nil || !done {
		t.Fatal("complete matching read was not received")
	}
	capture := append(bytes.Clone(initializeReply), readReply...)
	if err := sequence.validateCapture(process.StrictRunCapture{Prefix: capture, Bytes: len(capture)}); err != nil {
		t.Fatal(err)
	}
	capture[0] = ' '
	if err := sequence.validateCapture(process.StrictRunCapture{Prefix: capture, Bytes: len(capture)}); err == nil {
		t.Fatal("a different captured stream received sequence proof")
	}
}

func TestConfiguredReadSequenceRefusesEarlyEOFAndUncorrelatedResponses(t *testing.T) {
	for _, raw := range []string{
		`{"id":1,"result":{}}` + "\n",
		`{"id":0,"error":{"code":1,"message":"synthetic"}}` + "\n",
		`{"id":0,"result":{},"result":{}}` + "\n",
		`{"id":0,"result":null}` + "\n",
		`{"id":0,"result":{}}` + "\n" + `{"id":1,"result":{"config":{},"origins":{},"layers":[]}}` + "\n",
	} {
		sequence, err := newCodexConfiguredReadSequence(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		_, _, _ = sequence.Advance(context.Background(), nil, false)
		if _, _, err := sequence.Advance(context.Background(), []byte(raw), false); err == nil {
			t.Fatal("invalid or premature native response accepted")
		}
	}
	sequence, _ := newCodexConfiguredReadSequence(t.TempDir())
	_, _, _ = sequence.Advance(context.Background(), nil, false)
	if _, _, err := sequence.Advance(context.Background(), nil, true); err == nil {
		t.Fatal("EOF before matching response was successful")
	}
}
