package api

import (
	"strings"
	"testing"
)

func TestOperatorRouteOwnerStatusVersion(t *testing.T) {
	const v2 = `{"version":2,"id":8,"cmd":"aggregate-status"}` + "\n"
	if req, err := ReadOperatorAggregateStatusOpen(strings.NewReader(v2)); err != nil || req.Version != 2 || req.ID != 8 {
		t.Errorf("explicit v2 operator query: %+v, %v", req, err)
	}
	for _, invalid := range []string{
		`{"version":0,"id":8,"cmd":"aggregate-status"}`,
		`{"version":3,"id":8,"cmd":"aggregate-status"}`,
		`{"version":2,"id":0,"cmd":"aggregate-status"}`,
		`{"version":2,"id":8,"cmd":"aggregate-control-attach"}`,
	} {
		if req, err := ReadOperatorAggregateStatusOpen(strings.NewReader(invalid + "\n")); err == nil {
			t.Errorf("invalid operator query accepted: %+v", req)
		}
	}
	const legacyAttach = `{"version":1,"id":8,"cmd":"aggregate-control-attach"}`
	if _, err := ReadRouteAggregateStatusOpen(strings.NewReader(legacyAttach + "\n")); err != nil {
		t.Errorf("legacy child attach refused: %v", err)
	}
	if _, err := ReadRouteAggregateStatusOpen(strings.NewReader(strings.Replace(legacyAttach, `"version":1`, `"version":2`, 1) + "\n")); err == nil {
		t.Fatal("child decoder accepted v2")
	}
}
