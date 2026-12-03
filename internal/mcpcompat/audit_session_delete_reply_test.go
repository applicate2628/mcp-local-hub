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
	closeErr error
}

func (b *sessionDeleteFixtureBody) Read(p []byte) (int, error) {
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
	body := &sessionDeleteFixtureBody{closeErr: marker}
	err := ConsumeSessionDeleteReply(&http.Response{StatusCode: http.StatusNoContent, Body: body})
	var got *SessionDeleteReplyError
	if !errors.As(err, &got) || got.StatusCode != http.StatusNoContent || !errors.Is(err, marker) || body.closed != 1 {
		t.Fatalf("lost response status or close error: %v calls=%d", err, body.closed)
	}
}
