package daemon

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPHostDELETEReleasesOnlyMatchingGETStreams(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			testHTTPHostDELETEReleasesOnlyMatchingGETStreams(t, status)
		})
	}
}

func testHTTPHostDELETEReleasesOnlyMatchingGETStreams(t *testing.T, ackStatus int) {
	const (
		firstCredential = "Fixture first"
		otherCredential = "Fixture other"
		firstSession    = "first-session"
		otherSession    = "other-session"
		initialEvent    = "data: connected\n\n"
		nextEvent       = "data: still-connected\n\n"
	)
	type stream struct {
		reader *bufio.Reader
		events chan string
	}
	openEvents := make(chan chan string, 1)
	deleteArrived := make(chan chan int, 1)
	stopFixture := make(chan struct{})
	defer close(stopFixture)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			switch {
			case r.Header.Get("Authorization") == "":
				w.WriteHeader(http.StatusUnauthorized)
			case r.Header.Get("MCP-Protocol-Version") != "2025-11-25":
				w.WriteHeader(http.StatusBadRequest)
			default:
				// Acknowledge without closing any GET. The bridge owns
				// its own forwarding streams, even with this backend.
				reply := make(chan int, 1)
				select {
				case deleteArrived <- reply:
				case <-stopFixture:
					return
				}
				select {
				case code := <-reply:
					w.WriteHeader(code)
					if code == http.StatusOK {
						fmt.Fprint(w, "null")
					}
				case <-stopFixture:
				}
			}
			return
		}
		events := make(chan string, 1)
		openEvents <- events
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, initialEvent)
		flusher := w.(http.Flusher)
		flusher.Flush()
		for {
			select {
			case event := <-events:
				fmt.Fprint(w, event)
				flusher.Flush()
			case <-r.Context().Done():
				return
			case <-stopFixture:
				return
			}
		}
	}))
	t.Cleanup(upstream.Close)
	h := newHTTPHostAgainstURL(upstream.URL, upstream.Client())
	bridge := httptest.NewServer(h.HTTPHandler())
	t.Cleanup(bridge.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	readEvent := func(s stream, expected string) {
		t.Helper()
		got := make([]byte, len(expected))
		if _, err := io.ReadFull(s.reader, got); err != nil || string(got) != expected {
			t.Fatalf("SSE event = %q, %v, want %q", got, err, expected)
		}
	}
	get := func(sid, credential string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, bridge.URL+"/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Mcp-Session-Id", sid)
		req.Header.Set("Authorization", credential)
		resp, err := bridge.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	open := func(sid, credential string) stream {
		t.Helper()
		resp := get(sid, credential)
		t.Cleanup(func() { resp.Body.Close() })
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET status = %d, want 200", resp.StatusCode)
		}
		s := stream{reader: bufio.NewReader(resp.Body), events: <-openEvents}
		readEvent(s, initialEvent)
		return s
	}
	deleteSession := func(credential, protocol string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, bridge.URL+"/mcp", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Mcp-Session-Id", firstSession)
		req.Header.Set("Authorization", credential)
		req.Header.Set("MCP-Protocol-Version", protocol)
		resp, err := bridge.Client().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			return fmt.Errorf("local DELETE status = %d, want 204", resp.StatusCode)
		}
		return nil
	}

	first := open(firstSession, firstCredential)
	second := open(firstSession, firstCredential)
	differentUser := open(firstSession, otherCredential)
	differentSession := open(otherSession, firstCredential)

	if err := deleteSession("", "2025-11-25"); err != nil {
		t.Fatal(err)
	}
	first.events <- nextEvent
	readEvent(first, nextEvent)
	if err := deleteSession(firstCredential, "incompatible"); err != nil {
		t.Fatal(err)
	}
	first.events <- nextEvent
	readEvent(first, nextEvent)

	startDelete := func() (chan int, <-chan error) {
		t.Helper()
		deleted := make(chan error, 1)
		go func() { deleted <- deleteSession(firstCredential, "2025-11-25") }()
		select {
		case reply := <-deleteArrived:
			return reply, deleted
		case <-ctx.Done():
			t.Fatal("DELETE did not reach the upstream")
			return nil, nil
		}
	}
	assertPending := func() {
		t.Helper()
		resp := get(firstSession, firstCredential)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("overlapping GET status = %d, want 409", resp.StatusCode)
		}
	}
	firstReply, firstDelete := startDelete()
	secondReply, secondDelete := startDelete()
	assertPending()
	firstReply <- http.StatusServiceUnavailable
	if err := <-firstDelete; err != nil {
		t.Fatal(err)
	}
	assertPending()
	secondReply <- http.StatusMethodNotAllowed
	if err := <-secondDelete; err != nil {
		t.Fatal(err)
	}
	reopened := open(firstSession, firstCredential)

	reply, deleted := startDelete()
	assertPending()
	reply <- ackStatus
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}

	wantEOF := make(chan error, 3)
	for _, s := range []stream{first, second, reopened} {
		go func() {
			_, err := s.reader.ReadByte()
			wantEOF <- err
		}()
	}
	releaseDeadline := time.NewTimer(time.Second)
	defer releaseDeadline.Stop()
	for range 3 {
		select {
		case err := <-wantEOF:
			if err != io.EOF {
				t.Fatalf("matching GET receive returned %v, want EOF", err)
			}
		case <-releaseDeadline.C:
			t.Fatal("confirmed DELETE left a matching GET stream open")
		}
	}
	if occupied := len(h.getTokens); occupied != 2 {
		t.Fatalf("confirmed DELETE left %d occupied slots, want 2 independent streams", occupied)
	}
	for _, s := range []stream{differentUser, differentSession} {
		s.events <- nextEvent
		readEvent(s, nextEvent)
	}
}

type blockedHTTPHostGETWriter struct {
	header  http.Header
	entered chan struct{}
	unblock chan struct{}
	once    sync.Once
}

func (w *blockedHTTPHostGETWriter) Header() http.Header { return w.header }

func (w *blockedHTTPHostGETWriter) WriteHeader(int) {}

func (w *blockedHTTPHostGETWriter) Write([]byte) (int, error) {
	close(w.entered)
	<-w.unblock
	return 0, os.ErrDeadlineExceeded
}

func (w *blockedHTTPHostGETWriter) release() {
	w.once.Do(func() { close(w.unblock) })
}

func (w *blockedHTTPHostGETWriter) SetWriteDeadline(deadline time.Time) error {
	if !deadline.IsZero() {
		w.release()
	}
	return nil
}

func TestHTTPHostCancellationReleasesBlockedGETWrite(t *testing.T) {
	for _, cause := range []string{"confirmed DELETE", "fragment redirect", "host stop", "client cancellation"} {
		t.Run(cause, func(t *testing.T) {
			var redirected atomic.Bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if cause == "fragment redirect" && !redirected.Swap(true) {
					w.Header().Set("Location", "#fixture%2Fanchor")
					w.WriteHeader(http.StatusTemporaryRedirect)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: held\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}))
			t.Cleanup(upstream.Close)
			h := newHTTPHostAgainstURL(upstream.URL+"/mcp", upstream.Client())
			req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
			req.Header.Set("Mcp-Session-Id", "fixture")
			ctx, cancel := context.WithCancel(req.Context())
			defer cancel()
			dst := &blockedHTTPHostGETWriter{
				header:  make(http.Header),
				entered: make(chan struct{}),
				unblock: make(chan struct{}),
			}
			defer dst.release()
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				h.HTTPHandler().ServeHTTP(dst, req.WithContext(ctx))
			}()
			select {
			case <-dst.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("upstream event did not reach the test writer")
			}

			switch cause {
			case "confirmed DELETE", "fragment redirect":
				deletion := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
				deletion.Header.Set("Mcp-Session-Id", "fixture")
				ack := httptest.NewRecorder()
				h.HTTPHandler().ServeHTTP(ack, deletion)
				if ack.Code != http.StatusNoContent {
					t.Fatalf("local DELETE status = %d, want 204", ack.Code)
				}
			case "host stop":
				stopped := make(chan error, 1)
				go func() { stopped <- h.Stop() }()
				defer func() {
					close(h.childExited) // The fixture has no native subprocess to reap.
					if err := <-stopped; err != nil {
						t.Errorf("host stop failed: %v", err)
					}
				}()
			case "client cancellation":
				cancel()
			}
			select {
			case <-closed:
				if occupied := len(h.getTokens); occupied != 0 {
					t.Fatalf("GET handler returned with %d occupied slots, want 0", occupied)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation did not interrupt the blocked write")
			}
		})
	}
}

func TestHTTPHostOriginDeletePreservesRedirectedGET(t *testing.T) {
	for _, change := range []string{"endpoint", "path", "query", "credential"} {
		t.Run(change, func(t *testing.T) {
			const firstAuth, otherAuth = "Fixture origin", "Fixture redirect"
			const event = "data: redirected\n\n"
			arrived := make(chan string, 1)
			continueGET := make(chan struct{})
			serveGET := func(w http.ResponseWriter, r *http.Request) {
				arrived <- r.Header.Get("Authorization")
				select {
				case <-continueGET:
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, event)
				case <-r.Context().Done():
				}
			}
			target := httptest.NewServer(http.HandlerFunc(serveGET))
			t.Cleanup(target.Close)
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete:
					w.WriteHeader(http.StatusNoContent)
				case change == "endpoint":
					http.Redirect(w, r, target.URL+"/mcp", http.StatusTemporaryRedirect)
				case change == "path" && r.URL.Path == "/mcp":
					http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
				case change == "query" && r.URL.RawQuery == "":
					http.Redirect(w, r, "/mcp?route=other", http.StatusTemporaryRedirect)
				case change == "path" || change == "query" || r.Header.Get("Authorization") == otherAuth:
					serveGET(w, r)
				default:
					http.Redirect(w, r, "/mcp", http.StatusTemporaryRedirect)
				}
			}))
			t.Cleanup(origin.Close)
			h := newHTTPHostAgainstURL(origin.URL+"/mcp", origin.Client())
			expectedAuthorization := firstAuth
			if change == "credential" {
				expectedAuthorization = otherAuth
				client := *h.streamClient
				client.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
					r.Header.Set("Authorization", otherAuth)
					return nil
				}
				h.streamClient = &client
			}

			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			get := httptest.NewRequest(http.MethodGet, "/mcp", nil).WithContext(ctx)
			get.Header.Set("Mcp-Session-Id", "fixture")
			get.Header.Set("Authorization", firstAuth)
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				getReply := httptest.NewRecorder()
				h.HTTPHandler().ServeHTTP(getReply, get)
				finished <- getReply
			}()
			select {
			case authorization := <-arrived:
				if authorization != expectedAuthorization {
					t.Fatal("redirect reached upstream with the wrong credential")
				}
			case <-ctx.Done():
				t.Fatal("GET did not reach the redirected upstream")
			}

			deletion := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
			deletion.Header.Set("Mcp-Session-Id", "fixture")
			deletion.Header.Set("Authorization", firstAuth)
			ack := httptest.NewRecorder()
			h.HTTPHandler().ServeHTTP(ack, deletion)
			if ack.Code != http.StatusNoContent {
				t.Fatalf("local DELETE status = %d, want 204", ack.Code)
			}
			close(continueGET)
			select {
			case reply := <-finished:
				if reply.Code != http.StatusOK || reply.Body.String() != event {
					t.Fatalf("redirected GET = %d %q, want 200 %q", reply.Code, reply.Body.String(), event)
				}
			case <-ctx.Done():
				t.Fatal("redirected GET did not return")
			}
		})
	}
}
