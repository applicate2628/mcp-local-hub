package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-local-hub/internal/process"
)

type qualificationFakeHTTP func(*http.Request) (*http.Response, error)

func (f qualificationFakeHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type qualificationBody struct {
	io.Reader
	closes   int
	closeErr error
}

func (b *qualificationBody) Close() error { b.closes++; return b.closeErr }
func TestQualificationExchangeUsesRealReceiver(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, wire, media, method, id string
		status                        int
		closeFault                    bool
		wantErr                       bool
	}{
		{"json", `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}`, "application/json", "initialize", "1", 200, false, false},
		{"wrong-id", `{"jsonrpc":"2.0","id":2,"result":{}}`, "application/json", "initialize", "1", 200, false, true},
		{"rpc-error", `{"jsonrpc":"2.0","id":1,"error":{"code":-1}}`, "application/json", "initialize", "1", 200, false, true},
		{"sse-notification-before-reply", "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{}}\n\n", "text/event-stream", "initialize", "1", 200, false, false},
		{"sse-missing", "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/message\"}\n\n", "text/event-stream", "initialize", "1", 200, false, true},
		{"initialized", "", "application/json", "notifications/initialized", "", 202, false, false},
		{"initialized-rejected", "", "application/json", "notifications/initialized", "", 200, false, true},
		{"close-fault", `{"jsonrpc":"2.0","id":1,"result":{}}`, "application/json", "initialize", "1", 200, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &qualificationBody{Reader: strings.NewReader(tc.wire)}
			if tc.closeFault {
				body.closeErr = errors.New("close fault")
			}
			relay := &HTTPToStdioRelay{URL: "http://127.0.0.1:32123/mcp"}
			o := &mcpHTTPQualificationOwner{relay: relay, client: &http.Client{Transport: qualificationFakeHTTP(func(r *http.Request) (*http.Response, error) {
				if r.Context().Value(qualificationRequestContextKey{}) != ctx || r.Context().Done() != ctx.Done() {
					t.Fatal("work context replaced")
				}
				return &http.Response{StatusCode: tc.status, Header: http.Header{"Content-Type": []string{tc.media}}, Body: body}, nil
			})}}
			_, err := o.exchange(ctx, tc.method, tc.id, nil, tc.id == "")
			if (err != nil) != tc.wantErr {
				t.Fatalf("error=%v", err)
			}
			if body.closes != 1 || len(o.snapshot.Bodies) != 1 || !o.snapshot.Bodies[0].CloseAttempted {
				t.Fatal("original body not received exactly once")
			}
			if relay.getSessionID() != "" {
				t.Fatal("unvalidated initialize adopted session")
			}
		})
	}
}
func TestQualificationSessionCloseIsCached(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for _, fault := range []bool{false, true} {
		body := &qualificationBody{Reader: strings.NewReader("")}
		if fault {
			body.closeErr = errors.New("delete body fault")
		}
		r := &HTTPToStdioRelay{URL: "http://127.0.0.1:32123/mcp"}
		r.setSessionID("private-fixture-token")
		calls := 0
		o := &mcpHTTPQualificationOwner{relay: r, finished: true, transport: &http.Transport{}, snapshot: MCPHTTPQualificationSnapshot{ProtocolComplete: true}}
		o.client = &http.Client{Transport: qualificationFakeHTTP(func(req *http.Request) (*http.Response, error) {
			calls++
			if req.Method != "DELETE" || req.Header.Get(mcpSessionIDHeader) != "private-fixture-token" {
				t.Fatal("foreign session delete")
			}
			return &http.Response{StatusCode: 204, Body: body}, nil
		})}
		r.qualification = o
		first, err := r.CloseSessionObserved(ctx)
		second, again := r.CloseSessionObserved(ctx)
		if first != second || calls != 1 || body.closes != 1 {
			t.Fatal("cleanup replay")
		}
		if (err != nil) != fault || (again != nil) != fault || o.snapshot.Complete == fault {
			t.Fatal("failed close minted complete")
		}
	}
}
func TestQualificationZeroObservationRefuses(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if (&MCPHTTPQualificationObservation{}).Validate(ctx, MCPHTTPQualificationBinding{}) == nil {
		t.Fatal("zero observation admitted")
	}
	if (&MCPHTTPQualificationObservation{}).ReceiptSHA256() != "" {
		t.Fatal("zero receipt")
	}
}

// qualificationEndpointFixture stands in for the native listener observer. The
// relay still owns real HTTP exchanges, connection checks and session closure.
type qualificationEndpointFixture struct {
	endpointSHA, startSHA string
	retired               bool
	deadline              time.Time
	admissions            int
}

var errQualificationFixtureEndpoint = errors.New("fixture endpoint or original start differs")

func (s *qualificationEndpointFixture) ValidateOriginalEndpoint(ctx context.Context, endpointSHA, startSHA string) error {
	s.admissions++
	if s.retired || s.endpointSHA != endpointSHA || s.startSHA != startSHA {
		return errQualificationFixtureEndpoint
	}
	return ctx.Err()
}

func (s *qualificationEndpointFixture) ValidateOriginalConnection(ctx context.Context, conn *MCPHTTPOriginalConnection) error {
	if s.retired {
		return errQualificationFixtureEndpoint
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(s.deadline) {
		return errors.New("original request deadline missing from connection check")
	}
	return conn.ValidateEndpointSource(ctx, s, s.endpointSHA, s.startSHA)
}

func (*qualificationEndpointFixture) CloseObserved(context.Context) (*process.OriginalJobMemberCloseObservation, error) {
	return nil, errors.New("relay cannot close the host's original listener evidence")
}

func (*qualificationEndpointFixture) ValidateOriginalClose(context.Context, *process.OriginalJobMemberCloseObservation, string) error {
	return errors.New("relay cannot receive the host's original listener close")
}

func TestQualificationEndpointAdmissionAndRetiredReceipt(t *testing.T) {
	const session = "qualification-fixture"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodDelete && r.Header.Get(mcpSessionIDHeader) == session {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var request struct{ Method string }
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&request) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if request.Method != "initialize" && r.Header.Get(mcpSessionIDHeader) != session {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch request.Method {
		case "initialize":
			w.Header().Set(mcpSessionIDHeader, session)
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{},"serverInfo":{"name":"fixture","version":"1"}}}`)
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			io.WriteString(w, `{"jsonrpc":"2.0","id":2,"result":{"tools":[]}}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cleanup, stopCleanup := context.WithTimeout(t.Context(), 20*time.Second)
	defer stopCleanup()
	relay := &HTTPToStdioRelay{URL: server.URL + "/mcp"}
	source := &qualificationEndpointFixture{endpointSHA: qualificationSHA([]byte(relay.URL)), startSHA: qualificationSHA([]byte("original start"))}
	source.deadline, _ = ctx.Deadline()
	binding := MCPHTTPQualificationBinding{
		OperationID: "operation", QualificationID: "qualification", GenerationID: "generation",
		RequestIdentitySHA256: qualificationSHA([]byte("request")), SourceSHA256: qualificationSHA([]byte("source")),
		HostStartSHA256: source.startSHA, EndpointSHA256: source.endpointSHA, EndpointSource: source,
	}

	wrong := binding
	wrong.EndpointSHA256 = qualificationSHA([]byte("different endpoint"))
	if obs, err := relay.QualifyMCPObserved(ctx, wrong); err == nil || obs != nil || source.admissions != 0 {
		t.Fatalf("URL/digest mismatch reached original source: observation=%v err=%v calls=%d", obs != nil, err, source.admissions)
	}
	wrong = binding
	wrong.HostStartSHA256 = qualificationSHA([]byte("different start"))
	if obs, err := relay.QualifyMCPObserved(ctx, wrong); !errors.Is(err, errQualificationFixtureEndpoint) || obs != nil || source.admissions != 1 {
		t.Fatalf("original start refusal: observation=%v err=%v calls=%d", obs != nil, err, source.admissions)
	}
	obs, err := relay.QualifyMCPObserved(ctx, binding)
	if err != nil || obs == nil {
		t.Fatalf("qualify original endpoint: %v", err)
	}
	if err := obs.Validate(ctx, binding); err == nil {
		t.Fatal("qualification accepted before session close")
	}
	cancel()
	source.deadline, _ = cleanup.Deadline()
	closure, err := relay.CloseSessionObserved(cleanup)
	if err != nil {
		t.Fatal(err)
	}
	if err := obs.ReceiveClose(cleanup, closure); err != nil {
		t.Fatal(err)
	}

	server.Close()
	source.retired = true
	if live, err := (&HTTPToStdioRelay{URL: relay.URL}).QualifyMCPObserved(cleanup, binding); !errors.Is(err, errQualificationFixtureEndpoint) || live != nil {
		t.Fatalf("retired endpoint admitted new work: observation=%v err=%v", live != nil, err)
	}
	calls := source.admissions
	if err := obs.Validate(cleanup, binding); err != nil || source.admissions != calls || obs.ReceiptSHA256() == "" {
		t.Fatalf("receive original closed qualification: err=%v source calls=%d want=%d", err, source.admissions, calls)
	}
	otherSource := *source
	wrong = binding
	wrong.EndpointSource = &otherSource
	if err := obs.Validate(cleanup, wrong); err == nil {
		t.Fatal("distinct endpoint source received the original qualification")
	}
	canceled, stop := context.WithCancel(cleanup)
	stop()
	if err := obs.Validate(canceled, binding); err == nil {
		t.Fatal("canceled context received the qualification")
	}
}

type qualificationHeldClose struct {
	net.Conn
	started  chan struct{}
	release  chan struct{}
	closeErr error
	calls    atomic.Int32
}

func (c *qualificationHeldClose) Close() error {
	if c.calls.Add(1) == 1 {
		close(c.started)
	}
	<-c.release
	return errors.Join(c.Conn.Close(), c.closeErr)
}

type qualificationWaitContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *qualificationWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestQualificationJoinsOriginalSocketClose(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"success", nil}, {"original error", errors.New("original socket close error")}} {
		t.Run(tc.name, func(t *testing.T) {
			raw, peer := net.Pipe()
			defer peer.Close()
			held := &qualificationHeldClose{Conn: raw, started: make(chan struct{}), release: make(chan struct{}), closeErr: tc.err}
			release := sync.OnceFunc(func() { close(held.release) })
			defer release()
			conn := &mcpObservedConnection{Conn: held, idle: make(chan struct{})}
			close(conn.idle)
			first := make(chan error, 1)
			go func() { first <- conn.Close() }()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			select {
			case <-held.started:
			case <-ctx.Done():
				t.Fatal("original socket close did not start")
			}
			canceled, stop := context.WithCancel(ctx)
			stop()
			v, err := conn.closeObserved(canceled)
			if !errors.Is(err, context.Canceled) || !v.CloseAttempted || v.Closed {
				t.Fatalf("pending original close: %+v %v", v, err)
			}
			wait := &qualificationWaitContext{Context: ctx, waiting: make(chan struct{})}
			released := make(chan struct{})
			go func() {
				select {
				case <-wait.waiting:
				case <-ctx.Done():
				}
				release()
				close(released)
			}()
			v, err = conn.closeObserved(wait)
			<-released
			if !errors.Is(<-first, tc.err) || !errors.Is(err, tc.err) || v.Closed != (tc.err == nil) || !v.IOComplete || held.calls.Load() != 1 {
				t.Fatalf("original close settlement: %+v error=%v calls=%d", v, err, held.calls.Load())
			}
		})
	}
}

type qualificationHeldConnectionCheck struct {
	*qualificationEndpointFixture
	started, canceled, release chan struct{}
}

func (s *qualificationHeldConnectionCheck) ValidateOriginalConnection(ctx context.Context, conn *MCPHTTPOriginalConnection) error {
	if err := conn.ValidateEndpointSource(ctx, s, s.endpointSHA, s.startSHA); err != nil {
		return err
	}
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(s.deadline) {
		return errors.New("original request deadline missing from connection check")
	}
	close(s.started)
	<-ctx.Done()
	close(s.canceled)
	<-s.release
	return ctx.Err()
}

func TestQualificationCanceledConnectionCheckBlocksSessionClose(t *testing.T) {
	for _, side := range []string{"request", "transport"} {
		t.Run(side, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("unqualified connection sent HTTP bytes")
			}))
			defer server.Close()
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			request, cancelRequest := context.WithCancel(ctx)
			defer cancelRequest()
			transport, cancelTransport := context.WithCancel(context.WithoutCancel(qualificationRequestContext(request)))
			defer cancelTransport()
			deadline, _ := request.Deadline()
			source := &qualificationHeldConnectionCheck{
				qualificationEndpointFixture: &qualificationEndpointFixture{endpointSHA: qualificationSHA([]byte(server.URL + "/mcp")), startSHA: qualificationSHA([]byte("start")), deadline: deadline},
				started:                      make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{}),
			}
			release := sync.OnceFunc(func() { close(source.release) })
			defer release()
			relay := &HTTPToStdioRelay{URL: server.URL + "/mcp"}
			owner := &mcpHTTPQualificationOwner{relay: relay, finished: true, transport: &http.Transport{}, binding: MCPHTTPQualificationBinding{
				EndpointSHA256: source.endpointSHA, HostStartSHA256: source.startSHA, EndpointSource: source,
			}}
			relay.qualification = owner
			done := make(chan error, 1)
			go func() {
				_, err := owner.dialContext(transport, "tcp", server.Listener.Addr().String())
				done <- err
			}()
			select {
			case <-source.started:
			case err := <-done:
				t.Fatalf("original connection check did not start: %v", err)
			case <-ctx.Done():
				t.Fatal("original connection check did not start in bound")
			}
			if side == "request" {
				cancelRequest()
			} else {
				cancelTransport()
			}
			select {
			case <-source.canceled:
			case <-ctx.Done():
				t.Fatal("connection check missed cancellation")
			}
			if proof, err := relay.CloseSessionObserved(ctx); proof != nil || err == nil || err.Error() != "MCP_QUALIFICATION_CLOSE_INFLIGHT" {
				t.Fatalf("session settled with connection check outstanding: %+v %v", proof, err)
			}
			release()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatalf("original canceled connection check: %v", err)
			}
			proof, err := relay.CloseSessionObserved(ctx)
			if err != nil || proof == nil || !proof.complete || owner.snapshot.Complete {
				t.Fatalf("canceled qualification resource settlement: %+v %v", proof, err)
			}
		})
	}
}
