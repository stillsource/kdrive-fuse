package kdriveapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	scerr "github.com/scality/go-errors"

	"github.com/stillsource/kdrive-fuse/pkg/domain"
)

// fromResponse reads a failed response body, maps the status to a sentinel
// when possible, and wraps context using scality/go-errors.
func fromResponse(resp *http.Response, op string) error {
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	snippet = bytes.TrimSpace(snippet)

	sentinel := sentinelForStatus(resp.StatusCode)
	opts := []scerr.Option{
		scerr.WithIdentifier(uint32(resp.StatusCode)),
		scerr.WithDetailf("%s returned %d", op, resp.StatusCode),
		scerr.WithProperty("status_code", resp.StatusCode),
	}
	if len(snippet) > 0 {
		opts = append(opts, scerr.WithProperty("response_body", string(snippet)))
	}

	if sentinel != nil {
		return scerr.Wrap(sentinel, opts...)
	}
	httpErr := &domain.HTTPError{StatusCode: resp.StatusCode, Body: string(snippet)}
	opts = append(opts, scerr.CausedBy(httpErr))
	return scerr.Wrap(domain.ErrServer, opts...)
}

func sentinelForStatus(status int) error {
	switch {
	case status == http.StatusNotFound:
		return domain.ErrNotFound
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return domain.ErrAuth
	case status == http.StatusConflict:
		return domain.ErrConflict
	case status == http.StatusUnprocessableEntity, status == http.StatusBadRequest:
		return domain.ErrValidation
	case status == http.StatusTooManyRequests:
		return domain.ErrRateLimit
	case status >= 500:
		return nil // let caller see the raw HTTPError via ErrServer wrap
	}
	return nil
}

// shouldRetry reports whether a response status warrants a retry.
func shouldRetry(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests
}

// isRetryableError says whether a transport-level error (dial, TLS, etc.) is
// retryable. It is not once ctx is done. A deadline error while ctx is still
// live is a per-request timeout (one slow reply): it is retried only for an
// idempotent request, since the server may have applied the first one (a
// replayed upload creates "name (1)", a replayed mkdir gets 409).
func isRetryableError(ctx context.Context, err error, idempotent bool) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	return idempotent || !isTimeout(err)
}

// isTimeout reports a per-request timeout. The HTTP/2 header timeout is a
// net.Error with Timeout() true but does not match context.DeadlineExceeded.
// A dial timeout counts too: a POST then fails instead of being retried, the
// safe side when we can't tell whether it reached the server. A TLS handshake
// timeout does not count: no byte of the request was sent yet.
func isTimeout(err error) bool {
	// shortcut: net/http keeps the handshake error type private, so match its text.
	if strings.Contains(err.Error(), "TLS handshake timeout") {
		return false
	}
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}
