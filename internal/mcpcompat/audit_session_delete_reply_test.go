package mcpcompat

import (
	"errors"
	"io"
	"net/http"
	"testing"
)

type sessionDeleteFixtureBody struct {
	count    int
	closed   int
	infinite bool
	readErr  error
	closeErr error
}

func (b *sessionDeleteFixtureBody) Read(p []byte) (int, error) {
	if b.readErr != nil {
		return 0, b.readErr
	}
	if !b.infinite {
		return 0, io.EOF
	}
	clear(p)
	b.count += len(p)
	return len(p), nil
}
func (b *sessionDeleteFixtureBody) Close() error { b.closed++; return b.closeErr }

func TestConsumeSessionDeleteReplyBoundsDrainAndClosesOnce(t *testing.T) {
	body := &sessionDeleteFixtureBody{infinite: true}
	err := ConsumeSessionDeleteReply(&http.Response{StatusCode: http.StatusAccepted, Body: body})
	var got *SessionDeleteReplyError
	if !errors.As(err, &got) || got.StatusCode != http.StatusAccepted || got.Cause == nil {
		t.Fatalf("did not retain status and incomplete body: %v", err)
	}
	if body.count != sessionDeleteDrainLimit+1 || body.closed != 1 {
		t.Fatalf("drain count=%d close count=%d", body.count, body.closed)
	}
}

func TestConsumeSessionDeleteReplyRetainsCloseError(t *testing.T) {
	marker := errors.New("test close")
	for _, tt := range []struct {
		name    string
		status  int
		read    error
		close   error
		wantAck bool
	}{
		{name: "complete 200", status: http.StatusOK, wantAck: true},
		{name: "complete 204", status: http.StatusNoContent, wantAck: true},
		{name: "asynchronous 202", status: http.StatusAccepted},
		{name: "redirect 307", status: http.StatusTemporaryRedirect},
		{name: "missing 404", status: http.StatusNotFound},
		{name: "unsupported 405", status: http.StatusMethodNotAllowed},
		{name: "read failure 200", status: http.StatusOK, read: io.ErrUnexpectedEOF},
		{name: "close failure 200", status: http.StatusOK, close: marker},
		{name: "close failure 204", status: http.StatusNoContent, close: marker},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := &sessionDeleteFixtureBody{readErr: tt.read, closeErr: tt.close}
			err := ConsumeSessionDeleteReply(&http.Response{StatusCode: tt.status, Body: body})
			if body.closed != 1 {
				t.Fatalf("response body closed %d times, want once", body.closed)
			}
			if tt.wantAck {
				if err != nil {
					t.Fatalf("complete response not acknowledged: %v", err)
				}
				return
			}
			wantCause := tt.close
			if tt.read != nil {
				wantCause = tt.read
			}
			var got *SessionDeleteReplyError
			if !errors.As(err, &got) || got.StatusCode != tt.status || !errors.Is(got.Cause, wantCause) {
				t.Fatalf("response status or body error not preserved: got %v, want HTTP %d with cause %v", err, tt.status, wantCause)
			}
		})
	}
}
