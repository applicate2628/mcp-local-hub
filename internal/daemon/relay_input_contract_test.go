package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
)

type relayTerminalInputError struct{ err error }

func (r relayTerminalInputError) Read([]byte) (int, error) { return 0, r.err }

func TestRelayInputCombinedErrorsRemainVisible(t *testing.T) {
	failure := errors.New("independent input failure")
	for _, tc := range []struct {
		name  string
		input error
		want  error
	}{
		{"EOF", io.EOF, nil},
		{"canceled", context.Canceled, nil},
		{"wrapped_EOF", fmt.Errorf("adapter: %w", io.EOF), nil},
		{"wrapped_canceled", fmt.Errorf("adapter: %w", context.Canceled), nil},
		{"only_clean_leaves", errors.Join(io.EOF, fmt.Errorf("stop: %w", context.Canceled)), nil},
		{"failure", failure, failure},
		{"failure_with_EOF", errors.Join(failure, io.EOF), failure},
		{"failure_with_canceled", errors.Join(context.Canceled, failure), failure},
		{"wrapped_nested_failure", fmt.Errorf("adapter: %w", errors.Join(io.EOF, errors.Join(context.Canceled, failure))), failure},
		{"deadline_with_EOF", errors.Join(io.EOF, context.DeadlineExceeded), context.DeadlineExceeded},
		{"deadline_with_canceled", errors.Join(context.Canceled, context.DeadlineExceeded), context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &HTTPToStdioRelay{URL: "http://owned.fixture", Stdin: relayTerminalInputError{tc.input}, Stdout: io.Discard, Stderr: io.Discard, HTTPClient: &http.Client{Transport: qualificationFakeHTTP(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: http.NoBody}, nil
			})}}
			err := r.Run(context.Background())
			if tc.want == nil {
				if err != nil {
					t.Fatalf("clean input detach rejected: %v", err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("input outcome was hidden: got %v, want cause %v", err, tc.want)
			}
		})
	}
}
