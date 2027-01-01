package mcpcompat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestDrainToolsListRunawayPages(t *testing.T) {
	const request = `{"jsonrpc":"2.0","method":"tools/list","id":"tools/list:2","params":{"cursor":"start"}}`
	calls := 0
	got, err := DrainToolsList([]byte(request), 1<<20, func(body []byte, _ int64) ([]byte, int, error) {
		calls++
		if calls == 2 && strings.Contains(string(body), `"id":"tools/list:2"`) {
			t.Fatal("continuation reused the client id")
		}
		var req struct{ ID json.RawMessage }
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		page := []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"tools":[],"nextCursor":"%d"}}`, req.ID, calls))
		return page, len(page), nil
	})
	if err == nil || !strings.Contains(err.Error(), "pages") || calls != maxToolsListPages || got.Result != nil || got.Tools != nil {
		t.Fatalf("calls=%d result=%s err=%v", calls, got.Result, err)
	}
}

func TestDrainToolsListRejectsInitialCursorLoop(t *testing.T) {
	calls := 0
	got, err := DrainToolsList([]byte(`{"jsonrpc":"2.0","method":"tools/list","id":2,"params":{"cursor":""}}`), 100, func(body []byte, _ int64) ([]byte, int, error) {
		calls++
		page := json.RawMessage(`{"result":{"tools":[{}],"nextCursor":""}}`)
		return page, len(page), nil
	})
	if err == nil || !strings.Contains(err.Error(), "repeated cursor") || calls != 1 || got.Tools != nil {
		t.Fatalf("calls=%d tools=%s err=%v", calls, got.Tools, err)
	}
}
