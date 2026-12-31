package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func relayExpiryResponse(req *http.Request, status int, contentType, sid, body string) *http.Response {
	h := make(http.Header)
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	if sid != "" {
		h.Set(mcpSessionIDHeader, sid)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

// An accepted POST waits for the client's matching nested reply. The other
// fixture requests occupy slots until the owner releases the shared barrier.
type relayAdmissionGatedReader struct {
	ctx   context.Context
	ready <-chan struct{}
	io.Reader
}

func (r *relayAdmissionGatedReader) Read(p []byte) (int, error) {
	select {
	case <-r.ready:
		return r.Reader.Read(p)
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}

type relayAdmissionAckBody struct {
	io.ReadCloser
	settled chan<- struct{}
}

func (b relayAdmissionAckBody) Close() error {
	err := b.ReadCloser.Close()
	close(b.settled)
	return err
}

func TestRelayAdmissionKeepsNestedResponsesLive(t *testing.T) {
	longID := `"` + strings.Repeat("<>&", (maxStdinLineBytes-128)/3) + `"`
	for _, tc := range []struct {
		name, session              string
		requests                   int
		overflowFields, overflowID string
		uppercaseNoticeID          bool
	}{
		{"stateless", "", 1, "", "", false},
		{"saturated_notification", "session", maxConcurrentPOSTs, `"id":999`, "999", false},
		{"long_literal_id", "session", maxConcurrentPOSTs, `"id":` + longID, longID, false},
		{"mixed_case_canonical_first", "session", maxConcurrentPOSTs, `"id":65,"ID":1`, "65", false},
		{"mixed_case_canonical_last", "session", maxConcurrentPOSTs, `"ID":1,"id":65`, "65", false},
		{"uppercase_only_on_notification", "session", maxConcurrentPOSTs, `"id":999`, "999", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				input, inputWriter := io.Pipe()
				output, outputWriter := io.Pipe()
				allStarted, nestedForwarded := make(chan struct{}), make(chan struct{})
				replied, notificationAck := make(chan struct{}), make(chan struct{})
				var requests, replies, notifications atomic.Int32
				const nestedReply = `{"jsonrpc":"2.0","id":"nested","result":{}}`
				notification := `{"jsonrpc":"2.0","method":"notifications/progress","params":{"progressToken":"owned-nested","progress":1}}`
				if tc.uppercaseNoticeID {
					notification = `{"ID":1,` + notification[1:]
				}
				client := &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodDelete {
						return relayExpiryResponse(req, http.StatusNoContent, "", "", ""), nil
					}
					if req.Method != http.MethodPost {
						return relayExpiryResponse(req, http.StatusMethodNotAllowed, "", "", ""), nil
					}
					defer req.Body.Close()
					body, err := io.ReadAll(req.Body)
					if err != nil {
						return nil, err
					}
					meta, err := decodeJSONRPCMeta(body)
					if err != nil {
						return nil, err
					}
					if meta.Method == "initialize" {
						return relayExpiryResponse(req, 200, "application/json", tc.session, `{"jsonrpc":"2.0","id":"init","result":{"protocolVersion":"2025-11-25"}}`), nil
					}
					if req.Header.Get(mcpSessionIDHeader) != tc.session || req.Header.Get(mcpProtocolVersionHeader) != "2025-11-25" {
						t.Errorf("negotiated headers: session=%q version=%q", req.Header.Get(mcpSessionIDHeader), req.Header.Get(mcpProtocolVersionHeader))
					}
					switch meta.Method {
					case "notifications/initialized":
						return relayExpiryResponse(req, 202, "", "", ""), nil
					case "notifications/progress":
						ack := relayExpiryResponse(req, http.StatusAccepted, "", "", "")
						if tc.requests != maxConcurrentPOSTs || string(body) != notification || notifications.Add(1) != 1 {
							t.Errorf("unexpected or duplicate ordinary notification: %s", body)
						} else {
							ack.Body = relayAdmissionAckBody{ReadCloser: ack.Body, settled: notificationAck}
						}
						return ack, nil
					case "":
						if string(body) != nestedReply || replies.Add(1) != 1 {
							t.Errorf("unexpected or duplicate nested response: %s", body)
						} else {
							if tc.requests == maxConcurrentPOSTs {
								select {
								case <-notificationAck:
								default:
									t.Error("nested reply reached its owner before the ordinary notification acknowledgement")
								}
							}
							close(replied)
						}
						return relayExpiryResponse(req, http.StatusAccepted, "", "", ""), nil
					case "tools/call":
						if entered := requests.Add(1); entered == int32(tc.requests) {
							close(allStarted)
						} else if entered > int32(tc.requests) {
							t.Error("over-capacity request reached the effect owner")
							return relayExpiryResponse(req, http.StatusBadRequest, "", "", ""), nil
						}
						prefix := ""
						if string(meta.ID) == "1" {
							params := "{}"
							if tc.requests == maxConcurrentPOSTs {
								params = "{\"_meta\":{\"progressToken\":\"owned-nested\"}}"
							}
							prefix = fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":\"nested\",\"method\":\"sampling/createMessage\",\"params\":%s}\n\n", params)
						}
						result := fmt.Sprintf("data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n\n", meta.ID)
						response := relayExpiryResponse(req, 200, "text/event-stream", "", "")
						response.Body = io.NopCloser(io.MultiReader(strings.NewReader(prefix), &relayAdmissionGatedReader{ctx: req.Context(), ready: replied, Reader: strings.NewReader(result)}))
						return response, nil
					default:
						return nil, fmt.Errorf("unexpected method %q", meta.Method)
					}
				})}
				r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdin: input, Stdout: outputWriter, Stderr: io.Discard, InterruptStdin: inputWriter.Close, HTTPClient: client}
				done := make(chan error, 1)
				go func() { err := r.Run(ctx); _ = outputWriter.CloseWithError(err); done <- err }()
				type capture struct {
					lines []string
					err   error
				}
				captured := make(chan capture, 1)
				go func() {
					var lines []string
					scanner := bufio.NewScanner(output)
					scanner.Buffer(nil, int(maxRelayResponseBytes)+1)
					for scanner.Scan() {
						line := scanner.Text()
						lines = append(lines, line)
						if strings.Contains(line, `"method":"sampling/createMessage"`) {
							close(nestedForwarded)
						}
					}
					captured <- capture{lines, scanner.Err()}
				}()
				settled, captureJoined := false, false
				t.Cleanup(func() {
					cancel()
					_ = inputWriter.Close()
					_ = input.Close()
					_ = output.Close()
					_ = outputWriter.Close()
					if !settled {
						<-done
					}
					if !captureJoined {
						<-captured
					}
				})
				var initial strings.Builder
				initial.WriteString("{\"jsonrpc\":\"2.0\",\"id\":\"init\",\"method\":\"initialize\"}\n{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n")
				for id := 1; id <= tc.requests; id++ {
					fmt.Fprintf(&initial, "{\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"tools/call\"}\n", id)
				}
				if _, err := io.WriteString(inputWriter, initial.String()); err != nil {
					t.Fatal(err)
				}
				for _, ready := range []<-chan struct{}{allStarted, nestedForwarded} {
					select {
					case <-ready:
					case <-ctx.Done():
						t.Fatal("request/stdio barrier did not complete")
					}
				}
				control := ""
				if tc.requests == maxConcurrentPOSTs {
					overflow := `{"jsonrpc":"2.0",` + tc.overflowFields + `,"method":"tools/call"}`
					if _, err := io.WriteString(inputWriter, overflow+"\n"); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					select {
					case err := <-done:
						settled = true
						t.Fatalf("relay terminated while refusing the over-capacity frame: %v", err)
					default:
					}
					control = notification + "\n"
				}
				control += nestedReply + "\n"
				if _, err := io.WriteString(inputWriter, control); err != nil {
					t.Fatal(err)
				}
				if tc.requests == maxConcurrentPOSTs {
					synctest.Wait()
					select {
					case <-notificationAck:
					default:
						t.Fatal("ordinary notification acknowledgement still waits for an occupied request slot")
					}
				}
				_ = inputWriter.Close()
				err := <-done
				settled = true
				got := <-captured
				captureJoined = true
				if err != nil || got.err != nil {
					t.Fatalf("transport did not settle cleanly: Run=%v capture=%v", err, got.err)
				}
				if requests.Load() != int32(tc.requests) || replies.Load() != 1 {
					t.Fatalf("delivered requests=%d replies=%d", requests.Load(), replies.Load())
				}
				results := make(map[string]bool, tc.requests)
				refusals := 0
				for _, line := range got.lines {
					var reply struct {
						ID     json.RawMessage `json:"id"`
						Result json.RawMessage `json:"result"`
						Error  json.RawMessage `json:"error"`
					}
					if err := json.Unmarshal([]byte(line), &reply); err != nil {
						t.Fatal(err)
					}
					if len(reply.Error) != 0 && strings.Contains(line, "was not forwarded") {
						refusals++
						if id := string(reply.ID); id != tc.overflowID {
							if len(id) < 32 && len(tc.overflowID) < 32 {
								t.Errorf("refusal ID = %q, want %q", id, tc.overflowID)
							} else {
								t.Errorf("refusal did not preserve the raw ID (%d bytes, want %d)", len(id), len(tc.overflowID))
							}
						}
					} else if len(reply.Error) != 0 {
						t.Errorf("unexpected synthetic response with %d-byte ID", len(reply.ID))
					} else if len(reply.Result) != 0 && string(reply.ID) != `"init"` {
						id := string(reply.ID)
						if results[id] {
							t.Errorf("duplicate result for %s", id)
						}
						results[id] = true
					}
				}
				for id := 1; id <= tc.requests; id++ {
					if !results[fmt.Sprint(id)] {
						t.Errorf("missing result for %d", id)
					}
				}
				wantRefusals := 0
				if tc.requests == maxConcurrentPOSTs {
					wantRefusals = 1
				}
				if len(results) != tc.requests || refusals != wantRefusals || int(notifications.Load()) != wantRefusals {
					t.Fatalf("results=%d refusals=%d notifications=%d; want %d, %d, %d", len(results), refusals, notifications.Load(), tc.requests, wantRefusals, wantRefusals)
				}
			})
		})
	}
}

func TestRelayMarkedCancellation404RequiresNotification(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		live       bool
	}{
		{"notification", `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":1}}`, true},
		{"escaped_method_key", `{"jsonrpc":"2.0","\u006dethod":"notifications/cancelled","params":{"requestId":1}}`, true},
		{"null_id", `{"jsonrpc":"2.0","method":"notifications/cancelled","id":null,"params":{"requestId":1}}`, false},
		{"object_id", `{"jsonrpc":"2.0","method":"notifications/cancelled","id":{},"params":{"requestId":1}}`, false},
		{"mixed_envelope", `{"jsonrpc":"2.0","method":"notifications/cancelled","result":{}}`, false},
		{"method_alias_only", `{"jsonrpc":"2.0","METHOD":"notifications/cancelled","params":{"requestId":1}}`, false},
		{"invalid_utf8", `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"` + string([]byte{0xff}) + `"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sid = "confirmed-session"
			var posts atomic.Int32
			var diagnostic strings.Builder
			client := &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
				switch req.Method {
				case http.MethodGet:
					return relayExpiryResponse(req, http.StatusMethodNotAllowed, "", "", ""), nil
				case http.MethodDelete:
					return relayExpiryResponse(req, http.StatusNoContent, "", "", ""), nil
				}
				posts.Add(1)
				defer req.Body.Close()
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if string(body) != tc.body || req.Header.Get(mcpSessionIDHeader) != sid {
					t.Error("relay altered the forwarded envelope or session")
				}
				response := relayExpiryResponse(req, http.StatusNotFound, "", sid, "")
				response.Header.Set(mcpCancelOutcomeHeader, mcpCancelUnknownRequest)
				return response, nil
			})}
			r := &HTTPToStdioRelay{
				URL: "http://relay.fixture/mcp", Stdin: strings.NewReader(tc.body + "\n"),
				Stdout: io.Discard, Stderr: &diagnostic, HTTPClient: client,
			}
			if !r.setSession(sid, "2025-11-25") {
				t.Fatal("could not set fixture session")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := r.Run(ctx)
			if tc.live {
				if err != nil || !strings.Contains(diagnostic.String(), "unknown pending request") {
					t.Fatalf("valid target miss: Run=%v diagnostic=%q", err, diagnostic.String())
				}
			} else if !errors.Is(err, errRelaySessionLost) || strings.Contains(diagnostic.String(), "unknown pending request") {
				t.Fatalf("invalid notification suppressed session loss: Run=%v diagnostic=%q", err, diagnostic.String())
			}
			if posts.Load() != 1 {
				t.Fatalf("POST count = %d, want one", posts.Load())
			}
		})
	}
}

func TestRelaySessionExpiryStopsGETAndClearsNextInitialization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		input, writer := io.Pipe()
		defer input.Close()
		defer writer.Close()
		var gets atomic.Int32
		r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdin: input, Stdout: io.Discard, Stderr: io.Discard, InterruptStdin: writer.Close}
		r.HTTPClient = &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost {
				return relayExpiryResponse(req, 200, "application/json", "expired", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`), nil
			}
			if req.Method == http.MethodGet {
				gets.Add(1)
				return relayExpiryResponse(req, 404, "", "", ""), nil
			}
			return relayExpiryResponse(req, 200, "", "", "deleted"), nil
		})}
		done := make(chan error, 1)
		go func() { done <- r.Run(ctx) }()
		if _, err := io.WriteString(writer, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n"); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, errRelaySessionLost) || errors.Is(err, context.DeadlineExceeded) || gets.Load() != 1 {
			t.Fatalf("expired GET: error=%v requests=%d", err, gets.Load())
		}
		r.Stdin = strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n")
		r.InterruptStdin = nil
		r.HTTPClient = &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost || req.Header.Get(mcpSessionIDHeader) != "" || req.Header.Get(mcpProtocolVersionHeader) != "" {
				t.Errorf("new lifetime inherited negotiation: method=%s headers=%v", req.Method, req.Header)
			}
			return relayExpiryResponse(req, 200, "application/json", "", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`), nil
		})}
		if err := r.Run(context.Background()); err != nil {
			t.Fatalf("fresh stateless initialization: %v", err)
		}
	})
}

func TestRelaySessionExpiryTerminatesSDKConsumerWithoutReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		input, inputWriter := io.Pipe()
		output, outputWriter := io.Pipe()
		var initializes, effects atomic.Int32
		client := &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method != http.MethodPost {
				return relayExpiryResponse(req, 405, "", "", ""), nil
			}
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			meta, err := decodeJSONRPCMeta(body)
			if err != nil {
				return nil, err
			}
			switch meta.Method {
			case "initialize":
				initializes.Add(1)
				return relayExpiryResponse(req, 200, "application/json", "expired", fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"expiry-fixture","version":"1"}}}`, meta.ID)), nil
			case "notifications/initialized":
				return relayExpiryResponse(req, 202, "", "", ""), nil
			case "tools/call":
				effects.Add(1)
				return relayExpiryResponse(req, 404, "", "", ""), nil
			default:
				return nil, fmt.Errorf("unexpected method %q", meta.Method)
			}
		})}
		r := &HTTPToStdioRelay{URL: "http://relay.fixture/mcp", Stdin: input, Stdout: outputWriter, Stderr: io.Discard, InterruptStdin: inputWriter.Close, HTTPClient: client}
		done := make(chan error, 1)
		go func() { err := r.Run(ctx); _ = outputWriter.CloseWithError(err); done <- err }()
		var session *mcp.ClientSession
		settled := false
		t.Cleanup(func() {
			cancel()
			_ = inputWriter.Close()
			_ = input.Close()
			_ = output.Close()
			_ = outputWriter.Close()
			if session != nil {
				_ = session.Close()
			}
			if !settled {
				<-done
			}
		})
		consumer := mcp.NewClient(&mcp.Implementation{Name: "expiry-consumer", Version: "1"}, nil)
		var err error
		session, err = consumer.Connect(ctx, &mcp.IOTransport{Reader: output, Writer: inputWriter}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "effect", Arguments: map[string]any{}}); err == nil {
			t.Error("SDK accepted a result from an expired session")
		}
		err = <-done
		settled = true
		if !errors.Is(err, errRelaySessionLost) || ctx.Err() != nil || initializes.Load() != 1 || effects.Load() != 1 {
			t.Fatalf("session expiry: error=%v context=%v initializes=%d effects=%d", err, ctx.Err(), initializes.Load(), effects.Load())
		}
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "effect", Arguments: map[string]any{}}); err == nil || effects.Load() != 1 {
			t.Fatalf("expired SDK transport remained usable: error=%v effects=%d", err, effects.Load())
		}
	})
}

func TestRelayGETDoesNotRedirectBoundSession(t *testing.T) {
	for _, resume := range []bool{false, true} {
		t.Run(fmt.Sprintf("resume=%t", resume), func(t *testing.T) {
			var requests []string
			initial := &relayResumeBody{reader: strings.NewReader("id: cursor\nretry: 0\n\n")}
			redirect := &relayResumeBody{reader: strings.NewReader("")}
			r := &HTTPToStdioRelay{
				URL: "http://relay.invalid/mcp", Stdout: io.Discard, Stderr: io.Discard,
				sessionID: "bound-session", protocolVersion: "2025-11-25",
				HTTPClient: &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
					requests = append(requests, req.Method+" "+req.URL.Path)
					if req.URL.Path != "/mcp" {
						return &http.Response{StatusCode: http.StatusMethodNotAllowed, Body: http.NoBody}, nil
					}
					if req.Method == http.MethodPost {
						return relayResumeResponse(req, initial), nil
					}
					if req.Header.Get(mcpSessionIDHeader) != "bound-session" {
						t.Error("GET lost the session identity")
					}
					return &http.Response{StatusCode: http.StatusTemporaryRedirect,
						Header: http.Header{"Location": {"/other"}}, Body: redirect}, nil
				})},
			}
			var err error
			want := "GET /mcp"
			if resume {
				r.handlePOST(t.Context(), []byte(relayResumeRequest))
				err = r.postErr
				want = "POST /mcp,GET /mcp"
				if initial.closes != 1 {
					t.Errorf("POST body closes = %d", initial.closes)
				}
			} else {
				err = r.sseListener(t.Context())
			}
			if !errors.Is(err, errRelayRedirectRefused) || strings.Join(requests, ",") != want || redirect.closes != 1 || r.HTTPClient.CheckRedirect != nil {
				t.Fatalf("error=%v requests=%v closes=%d", err, requests, redirect.closes)
			}
		})
	}
}

type relayBorrowedInput struct {
	*io.PipeReader
	closed atomic.Int32
}

func (r *relayBorrowedInput) Close() error {
	r.closed.Add(1)
	return r.PipeReader.Close()
}

func TestRelayExpiredSessionLeavesBorrowedInputToOwner(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		reader, writer := io.Pipe()
		defer reader.Close()
		defer writer.Close()
		input := &relayBorrowedInput{PipeReader: reader}
		expiry := make(chan struct{})
		r := &HTTPToStdioRelay{
			URL: "http://relay.fixture/mcp", Stdin: input, Stdout: io.Discard, Stderr: io.Discard,
			HTTPClient: &http.Client{Transport: relayResumeTransport(func(req *http.Request) (*http.Response, error) {
				switch req.Method {
				case http.MethodPost:
					return relayExpiryResponse(req, http.StatusOK, "application/json", "expiring",
						`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`), nil
				case http.MethodGet:
					close(expiry)
					return relayExpiryResponse(req, http.StatusNotFound, "", "", ""), nil
				default:
					return relayExpiryResponse(req, http.StatusOK, "", "", "deleted"), nil
				}
			})},
		}
		done := make(chan error, 1)
		go func() { done <- r.Run(t.Context()) }()
		if _, err := io.WriteString(writer, "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n"); err != nil {
			t.Fatal(err)
		}
		<-expiry
		synctest.Wait()
		if input.closed.Load() != 0 {
			t.Error("borrowed input was closed by the relay")
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, errRelaySessionLost) || input.closed.Load() != 0 {
			t.Fatalf("Run error = %v, borrowed reader closes = %d", err, input.closed.Load())
		}
	})
}
