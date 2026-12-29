//go:build windows

package cli

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestCommittedAdoptedRetirementSettlement(t *testing.T) {
	failure := errors.New("synthetic observation failure")
	for _, tc := range []struct {
		name  string
		want  []string
		cause error
	}{
		{"success", []string{"dispatch", "wait", "release"}, nil},
		{"cancel before", nil, context.Canceled},
		{"denied", []string{"dispatch"}, failure},
		{"missing write proof", []string{"dispatch"}, errors.New("rejected")},
		{"lost response", []string{"dispatch", "wait", "release"}, failure},
		{"cancel after write", []string{"dispatch", "wait", "release"}, context.Canceled},
		{"unknown exit", []string{"dispatch", "wait"}, failure},
		{"occupied namespace or ports", []string{"dispatch", "wait", "release"}, failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.name == "cancel before" {
				cancel()
			}
			var events []string
			err := settleCommittedAdoptedSupervisor(ctx, func(c context.Context) (bool, error) {
				events = append(events, "dispatch")
				if _, ok := c.Deadline(); !ok {
					t.Fatal("unbounded control request")
				}
				switch tc.name {
				case "denied":
					return false, failure
				case "missing write proof":
					return false, nil
				case "lost response":
					return true, failure
				case "cancel after write":
					cancel()
				}
				return true, nil
			}, func(c context.Context) error {
				events = append(events, "wait")
				if _, ok := c.Deadline(); !ok || c.Err() != nil {
					t.Fatal("original exit observation lacks independent bounded settlement")
				}
				if tc.name == "unknown exit" {
					return failure
				}
				return nil
			}, func(c context.Context) error {
				events = append(events, "release")
				if c.Err() != nil {
					t.Fatal("namespace proof abandoned")
				}
				if tc.name == "occupied namespace or ports" {
					return failure
				}
				return nil
			})
			if !reflect.DeepEqual(events, tc.want) || (err == nil) != (tc.cause == nil) || tc.name != "missing write proof" && !errors.Is(err, tc.cause) {
				t.Fatalf("received %v: %v", events, err)
			}
		})
	}
}
