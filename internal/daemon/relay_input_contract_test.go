package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

// Like the idle-input case from #629, but with an admitted POST whose
// response is still outstanding when the ordinary GET cannot deliver output.
func TestRelayOutputFailureSettlesOwnedInputAndPendingPOST(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		input, feed := io.Pipe()
		defer input.Close()
		defer feed.Close()

		postStarted := make(chan struct{})
		postFinished := make(chan struct{})
		sendEvent := make(chan struct{})
		sseBody := &relayResumeBody{reader: strings.NewReader("data: {\"jsonrpc\":\"2.0\",\"method\":\"notice\"}\n\n")}
		var posts, interrupts atomic.Int32
		var deletes int
		client := &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
			switch req.Method {
			case http.MethodPost:
				defer req.Body.Close()
				if posts.Add(1) != 1 {
					return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
				}
				close(postStarted)
				defer close(postFinished)
				<-req.Context().Done()
				return nil, req.Context().Err()
			case http.MethodGet:
				select {
				case <-sendEvent:
					return relayResumeResponse(req, sseBody), nil
				case <-req.Context().Done():
					return nil, req.Context().Err()
				}
			case http.MethodDelete:
				deletes++
				if req.Header.Get(mcpSessionIDHeader) != "fixture-session" ||
					req.Header.Get(mcpProtocolVersionHeader) != "2025-11-25" {
					t.Error("DELETE did not use the admitted session and version")
				}
				select {
				case <-postFinished:
				default:
					t.Error("DELETE preceded settlement of the accepted POST")
				}
				return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
			default:
				return nil, fmt.Errorf("unexpected fixture method %s", req.Method)
			}
		})}
		r := &HTTPToStdioRelay{
			URL: "http://owned.fixture/mcp", Stdin: input, Stdout: fixtureModernShortStdout{},
			Stderr: io.Discard, HTTPClient: client,
			InterruptStdin: func() error {
				interrupts.Add(1)
				return feed.CloseWithError(context.Canceled)
			},
		}
		r.setSession("fixture-session", "2025-11-25")

		done := make(chan error, 1)
		go func() { done <- r.Run(ctx) }()
		if _, err := io.WriteString(feed, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\"}\n"); err != nil {
			t.Fatal(err)
		}
		<-postStarted
		synctest.Wait() // The POST and the next input read are both blocked.
		close(sendEvent)
		synctest.Wait()

		var runErr error
		select {
		case runErr = <-done:
		default:
			t.Error("stdout failed but the relay still waits for input or the accepted POST")
			cancel() // Settle the uncorrected run without masking the assertion.
			runErr = <-done
		}
		if !errors.Is(runErr, io.ErrShortWrite) {
			t.Errorf("Run lost the original short-write error: %v", runErr)
		}
		if interrupts.Load() != 1 || posts.Load() != 1 || deletes != 1 || sseBody.closes != 1 {
			t.Fatalf("interrupt/POST/DELETE/GET close counts = %d/%d/%d/%d, want 1/1/1/1",
				interrupts.Load(), posts.Load(), deletes, sseBody.closes)
		}
		if n, err := io.WriteString(feed, "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\"}\n"); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
			t.Errorf("owned input accepted work after shutdown: %d bytes, %v", n, err)
		}
	})
}

// Exercise the three POST-side output producers with another call in flight.
func TestRelayPOSTOutputFailureSettlesOwnedInputAndPendingPOST(t *testing.T) {
	writeFailure := errors.New("output failed")
	for _, tc := range []struct {
		name, contentType, payload string
		status                     int
		shortWrite                 bool
	}{
		{"POST", "application/json", relayResumeResult, http.StatusOK, true},
		{"POST_SSE", "text/event-stream", "data: " + relayResumeResult + "\n\n", http.StatusOK, false},
		{"synthetic", "", "", http.StatusAccepted, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const pendingRequest = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
				const lateRequest = `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				input, inputWriter := io.Pipe()
				defer input.Close()
				defer inputWriter.Close()
				initial := pendingRequest + "\n" + relayResumeRequest + "\n"

				deliver := make(chan struct{})
				pendingSettled := make(chan struct{})
				var interrupts, posts, gets, deletes atomic.Int32
				resultBody := &relayResumeBody{reader: strings.NewReader(tc.payload)}
				result := func() (*http.Response, error) {
					<-deliver
					return &http.Response{
						StatusCode: tc.status,
						Header:     http.Header{"Content-Type": []string{tc.contentType}},
						Body:       resultBody,
					}, nil
				}
				transport := relayResumeTransport(func(req *http.Request) (*http.Response, error) {
					switch req.Method {
					case http.MethodPost:
						posts.Add(1)
						payload, err := io.ReadAll(req.Body)
						_ = req.Body.Close()
						if err != nil {
							return nil, err
						}
						switch string(payload) {
						case pendingRequest:
							<-req.Context().Done()
							close(pendingSettled)
							return nil, req.Context().Err()
						case relayResumeRequest:
							return result()
						default:
							t.Errorf("relay admitted a new POST after output failure: %s", payload)
							return &http.Response{StatusCode: http.StatusAccepted, Body: http.NoBody}, nil
						}
					case http.MethodGet:
						gets.Add(1)
						<-req.Context().Done()
						return nil, req.Context().Err()
					case http.MethodDelete:
						deletes.Add(1)
						if id := req.Header.Get(mcpSessionIDHeader); id != "owned-session" {
							t.Errorf("DELETE session %q, want owned-session", id)
						}
						select {
						case <-pendingSettled:
						default:
							t.Error("DELETE preceded settlement of the pending POST")
						}
						if resultBody.closes != 1 {
							t.Errorf("response body closed %d times before DELETE", resultBody.closes)
						}
						return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody}, nil
					default:
						return nil, fmt.Errorf("unexpected method %s", req.Method)
					}
				})

				cause, wantWrites := writeFailure, 1
				if tc.shortWrite {
					cause, wantWrites = io.ErrShortWrite, 2
				}
				var writes int
				r := &HTTPToStdioRelay{
					URL:   "http://owned.fixture/mcp",
					Stdin: io.MultiReader(strings.NewReader(initial), input),
					Stdout: relayOutputTestWriter(func(p []byte) (int, error) {
						writes++
						if !tc.shortWrite {
							return 0, writeFailure
						}
						if writes == 1 {
							return len(p), nil
						}
						return 0, nil // Missing newline from a short write with no Writer error.
					}),
					HTTPClient: &http.Client{Transport: transport},
					InterruptStdin: func() error {
						interrupts.Add(1)
						defer inputWriter.Close()
						_, err := io.WriteString(inputWriter, lateRequest+"\n")
						return err
					},
				}
				if !r.setSession("owned-session", "2025-11-25") {
					t.Fatal("could not establish fixture session")
				}
				done := make(chan error, 1)
				go func() { done <- r.Run(ctx) }()
				synctest.Wait() // Input and the pending POST are blocked before the failing reply.
				close(deliver)
				synctest.Wait()
				var runErr error
				select {
				case runErr = <-done:
				default:
					t.Error("output failure left Run waiting on open input or owned HTTP work")
					cancel()
					runErr = <-done
				}
				if !errors.Is(runErr, cause) {
					t.Errorf("Run error %v does not retain output cause %v", runErr, cause)
				}
				if writes != wantWrites || interrupts.Load() != 1 || posts.Load() != 2 || gets.Load() != 1 || deletes.Load() != 1 {
					t.Errorf("writes=%d interrupts=%d POSTs=%d GETs=%d DELETEs=%d, want %d/1/2/1/1",
						writes, interrupts.Load(), posts.Load(), gets.Load(), deletes.Load(), wantWrites)
				}
			})
		})
	}
}

type relayOutputTestWriter func([]byte) (int, error)

func (f relayOutputTestWriter) Write(p []byte) (int, error) { return f(p) }
