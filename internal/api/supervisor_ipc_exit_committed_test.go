package api

import (
	"encoding/json"
	"testing"
)

func TestSupervisorExitCommittedFinalReply(t *testing.T) {
	accepted := supervisorIPCRawResponse{ID: 17, OK: true, Final: true, Result: json.RawMessage(`{"graceful_exit_initiated":true}`)}
	if err := validateSupervisorExitResponse(accepted, 17, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*supervisorIPCRawResponse)
	}{
		{"nonfinal", func(r *supervisorIPCRawResponse) { r.Final = false }},
		{"other request", func(r *supervisorIPCRawResponse) { r.ID++ }},
		{"negative", func(r *supervisorIPCRawResponse) { r.OK = false }},
		{"conflict", func(r *supervisorIPCRawResponse) { r.Error = &IPCErr{Code: "SYNTHETIC"} }},
		{"missing", func(r *supervisorIPCRawResponse) { r.Result = nil }},
		{"refused", func(r *supervisorIPCRawResponse) { r.Result = json.RawMessage(`{"graceful_exit_initiated":false}`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := accepted
			tc.change(&response)
			if validateSupervisorExitResponse(response, 17, true) == nil {
				t.Fatal("unconfirmed exit accepted")
			}
			if tc.name == "nonfinal" && validateSupervisorExitResponse(response, 17, false) != nil {
				t.Fatal("legacy reply contract changed")
			}
		})
	}
}
