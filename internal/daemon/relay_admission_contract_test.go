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
