// Package httppolicy is the host-neutral HTTP retry and usage policy shared
// by origin clients (Atlassian via atlhttp, Linear). It owns which statuses
// are retryable, backoff plus Retry-After, the error-body snippet, the
// response byte cap, and the Usage/Meter counters.
//
// It deliberately does not own Base/Auth/path joining (atlhttp's host pin:
// the Authorization header never leaves the configured site), Linear's
// bare-key Authorization header, Linear's x-ratelimit-* headers, or
// rejected-credential sentinels. ErrAuth stays per host family so Linear
// need not share atlhttp.ErrAuth (GDK-274).
package httppolicy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxBody is the response-body cap applied with io.LimitReader. Both
// atlhttp.DoRaw and linear.Client.gql used 64<<20; one constant keeps them
// from drifting.
const MaxBody int64 = 64 << 20

// MaxWait is the ceiling on exponential backoff. Retry-After seconds replace
// the backoff outright and are not themselves capped here — matching the
// previous atlhttp/linear wait() bodies.
const MaxWait = 30 * time.Second

// DefaultRetries is the production attempt budget origin clients apply in New.
const DefaultRetries = 5

// DefaultBackoff is the first retry wait; Wait doubles it per attempt up to
// MaxWait.
const DefaultBackoff = time.Second

// DefaultTimeout is the HTTP client timeout origin clients apply in New: 60s,
// or GADAK_HTTP_TIMEOUT for an origin that needs longer to answer one request.
// The variable is read on the first call, not at package init, so a process
// that never builds an origin client does not warn about a bad value.
var DefaultTimeout = sync.OnceValue(func() time.Duration {
	return timeoutFromEnv(os.Getenv("GADAK_HTTP_TIMEOUT"))
})

// Timeout is the request timeout for a workspace whose config asks for sec
// seconds (0 = not set). GADAK_HTTP_TIMEOUT wins, so one run can differ from
// the stored setting; the setting is what reaches a desktop app or a service,
// which never see a shell's environment (GDK-2139).
func Timeout(sec int) time.Duration {
	if sec <= 0 || os.Getenv("GADAK_HTTP_TIMEOUT") != "" {
		return DefaultTimeout()
	}
	return time.Duration(sec) * time.Second
}

// timeoutFromEnv reads a Go duration ("5m") or seconds ("300"); 0 means
// no limit. Empty is unset, and a value it cannot use falls back and says so.
func timeoutFromEnv(v string) time.Duration {
	const fallback = 60 * time.Second
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		d, err = time.ParseDuration(v + "s")
	}
	if err != nil || d < 0 {
		fmt.Fprintf(os.Stderr, "gadak: ignoring GADAK_HTTP_TIMEOUT=%q (want a duration like 5m, or seconds; 0 for no limit) — using %s\n", v, fallback)
		return fallback
	}
	return d
}

// IsRetryable is the read-path retry set: throttle and transient server
// errors. 501 and 505 are answers, not transients. Writes use
// IsRetryableWrite — a 500 may mean the mutation applied.
func IsRetryable(code int) bool {
	switch code {
	case 429, 500, 502, 503, 504:
		return true
	}
	return false
}

// IsRetryableWrite is the mutating retry set: 429 and 503 only.
func IsRetryableWrite(code int) bool {
	return code == 429 || code == 503
}

// IsAnswer reports whether err is an origin's answer folded into an error,
// which the Do loops must return on the first attempt instead of walking
// the backoff ladder. A RoundTripper that rewrites a response into an
// error (the paired transport folds a 501 — a route the home serve
// predates — into a PairingError, GDK-1762) bypasses the status check
// above by construction; this marker puts the "answers are not
// transients" rule back in force on the error path too. A folded dial
// failure stays retryable by simply not implementing the marker.
func IsAnswer(err error) bool {
	var a interface{ Answer() bool }
	return errors.As(err, &a) && a.Answer()
}

// Wait sleeps for the retry delay: backoff<<attempt, capped at MaxWait,
// replaced by a positive Retry-After (integer seconds; Atoi). A non-nil
// meter records the time actually spent. Cancel stops the wait and is
// still recorded.
func Wait(ctx context.Context, backoff time.Duration, attempt int, retryAfter string, meter *Meter) error {
	d := backoff << attempt
	if d > MaxWait {
		d = MaxWait
	}
	if s, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && s > 0 {
		d = time.Duration(s) * time.Second
	}
	if d <= 0 {
		return ctx.Err()
	}
	start := time.Now()
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		meter.NoteWait(time.Since(start))
		return ctx.Err()
	case <-timer.C:
		meter.NoteWait(time.Since(start))
		return nil
	}
}

// Snippet trims and truncates a response body for error messages.
func Snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 400 {
		return s[:400] + "…"
	}
	return s
}

// UploadTimeout bounds a request that carries a file. DefaultTimeout covers
// sending the body too, so a large file on a slow link ran out of it.
const UploadTimeout = 30 * time.Minute

// UploadClient is hc with room for the body; everything else is hc's own. It
// only ever extends the timeout: a longer one, or none (0), is kept.
func UploadClient(hc *http.Client) *http.Client {
	c := *hc
	if c.Timeout > 0 && c.Timeout < UploadTimeout {
		c.Timeout = UploadTimeout
	}
	return &c
}

// KeepMethod is the origin clients' CheckRedirect. net/http follows a 301 or
// 302 by turning a POST into a GET without its body, so behind an http://
// address that redirects to https:// a write would answer 200 and write
// nothing. The refusal names the address that works.
func KeepMethod(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if req.Method != via[0].Method {
		return fmt.Errorf("the site redirects to %s://%s and a %s does not survive a redirect — use that address as the site", req.URL.Scheme, req.URL.Host, via[0].Method)
	}
	return nil
}
