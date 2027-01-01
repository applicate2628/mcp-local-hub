package mcpcompat

import (
	"errors"
	"fmt"
	"io"
	"net/http"
)

const sessionDeleteDrainLimit = 1 << 20

// SessionDeleteReplyError retains the immediate endpoint response status.
// It does not prove which upstream issued the session ID or whether a
// downstream peer behind a bridge released it.
type SessionDeleteReplyError struct {
	StatusCode int
	Cause      error
}

func (e *SessionDeleteReplyError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("MCP session DELETE response incomplete (HTTP %d)", e.StatusCode)
	}
	return fmt.Sprintf("MCP session DELETE not acknowledged (HTTP %d)", e.StatusCode)
}

func (e *SessionDeleteReplyError) Unwrap() error { return e.Cause }

// ConsumeSessionDeleteReply drains a bounded body and closes it. An immediate,
// complete 200 or 204 acknowledges the DELETE at this endpoint only. A 404, 405,
// asynchronous response, or body failure is not equivalent to that ack.
func ConsumeSessionDeleteReply(resp *http.Response) error {
	if resp == nil {
		return errors.New("MCP session DELETE response missing")
	}
	if resp.Body == nil {
		return &SessionDeleteReplyError{StatusCode: resp.StatusCode, Cause: errors.New("response body missing")}
	}
	n, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, sessionDeleteDrainLimit+1))
	if readErr == nil && n > sessionDeleteDrainLimit {
		readErr = errors.New("response drain limit exceeded")
	}
	cause := errors.Join(readErr, resp.Body.Close())
	if cause != nil || (resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent) {
		return &SessionDeleteReplyError{StatusCode: resp.StatusCode, Cause: cause}
	}
	return nil
}

// SessionDeleteNoRedirect keeps a captured session's DELETE addressed to the
// original request endpoint. The caller still owns the original 3xx reply.
func SessionDeleteNoRedirect(_ *http.Request, _ []*http.Request) error {
	return http.ErrUseLastResponse
}
