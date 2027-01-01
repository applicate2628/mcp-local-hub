package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLSPRegistrationLeaseReadinessCancellation(t *testing.T) {
	entered := make(chan (<-chan struct{}), 1)
	release := make(chan struct{})

	svr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var request struct {
			Method string `json:"method"`
		}
		if err != nil || r.Method != http.MethodPost ||
			json.Unmarshal(body, &request) != nil || request.Method != "initialize" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		requestDone := r.Context().Done()
		select {
		case entered <- requestDone:
		default:
		}

		select {
		case <-requestDone:
		case <-release:
		}
	}))
	port := svr.Listener.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var readinessErr error
	t.Cleanup(func() {
		cancel()
		close(release)
		svr.CloseClientConnections()
		svr.Close()
		<-done
	})

	guard := time.NewTimer(1500 * time.Millisecond)
	defer guard.Stop()

	go func() {
		defer close(done)
		readinessErr = verifyProxyReadyForServerNamesContext(ctx, port, 10*time.Second, nil)
	}()

	var requestDone <-chan struct{}
	select {
	case requestDone = <-entered:
	case <-done:
		t.Fatal("readiness returned before the initialize request arrived")
	case <-guard.C:
		t.Fatal("initialize request did not arrive before the test guard expired")
	}

	select {
	case <-requestDone:
		t.Fatal("initialize request was canceled before the caller canceled")
	default:
	}
	cancel()

	select {
	case <-done:
		if !errors.Is(readinessErr, context.Canceled) {
			t.Fatal("readiness did not return context.Canceled")
		}
	case <-guard.C:
		t.Fatal("readiness did not return before the test guard expired")
	}

	select {
	case <-requestDone:
	case <-guard.C:
		t.Fatal("server request context was not canceled before the test guard expired")
	}
}
