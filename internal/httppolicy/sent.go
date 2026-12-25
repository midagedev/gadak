package httppolicy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

// TimeoutAttempts is the attempt budget of a read the origin received and did
// not answer in time. The full ladder is for a network that may heal; an
// origin that is too slow for the limit is asked once more, not five times,
// because each abandoned query keeps running on its side (GDK-2137).
const TimeoutAttempts = 2

// Sent tells whether an attempt reached the wire.
type Sent struct {
	v    atomic.Bool
	last *Sent // what TimeoutOnce handed its caller, if it was asked
}

type timeoutOnceKey struct{}

// TimeoutOnce marks requests whose caller answers a timeout itself, by asking
// for less, so the client must not repeat the same request first (GDK-2138).
// The record tells of the last attempt.
func TimeoutOnce(ctx context.Context) (context.Context, *Sent) {
	last := &Sent{}
	return context.WithValue(ctx, timeoutOnceKey{}, last), last
}

// TimedOut reports whether err is the origin taking too long over a request
// it received. A connection that never came about is a timeout as well, but
// asking for less does not help it.
func (s *Sent) TimedOut(err error) bool { return s.v.Load() && IsTimeout(err) }

// IsTimeout reports whether err is a request that ran out of time.
func IsTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// TrackSent returns a context for one attempt and the record it fills. The
// mark is set when the headers are written, which is before the origin can
// act, so a write that may have been applied is never reported as unsent. A
// transport that does not support httptrace (the in-process tracker) leaves
// it unset.
func TrackSent(ctx context.Context) (context.Context, *Sent) {
	s := &Sent{}
	s.last, _ = ctx.Value(timeoutOnceKey{}).(*Sent)
	if s.last != nil {
		s.last.v.Store(false)
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteHeaders: func() {
			s.v.Store(true)
			if s.last != nil {
				s.last.v.Store(true)
			}
		},
	}), s
}

// WriteErr is err as a state-changing caller must see it: an UnansweredError
// when the request went out and no answer came back, err itself otherwise.
func (s *Sent) WriteErr(err error) error {
	if err == nil || !s.v.Load() || IsAnswer(err) {
		return err
	}
	return &UnansweredError{Err: err}
}

// RetryRead reports whether a read that failed with a transport error on this
// attempt (0-based) gets another one.
func (s *Sent) RetryRead(err error, attempt, retries int) bool {
	if IsAnswer(err) {
		return false
	}
	if s.TimedOut(err) {
		if s.last != nil {
			return false
		}
		retries = min(retries, TimeoutAttempts)
	}
	return attempt < retries-1
}

// UnansweredError is a write whose request went out and whose answer never
// came: the origin may have applied it. Repeating it can create the same
// issue or comment twice, so no surface may word it as "try again" (GDK-2134).
type UnansweredError struct{ Err error }

func (e *UnansweredError) Error() string {
	return "the request was sent but no answer came back, so the change may already be saved — check before you repeat it: " + e.Err.Error()
}

func (e *UnansweredError) Unwrap() error { return e.Err }

// DoWrite sends one state-changing request, once.
func DoWrite(hc *http.Client, req *http.Request) (*http.Response, error) {
	ctx, sent := TrackSent(req.Context())
	res, err := hc.Do(req.WithContext(ctx))
	return res, sent.WriteErr(err)
}

// errSilent ends a streamed exchange whose other side stopped sending.
type errSilent struct{ limit time.Duration }

func (e errSilent) Error() string   { return "no data for " + e.limit.String() }
func (e errSilent) Timeout() bool   { return true }
func (e errSilent) Temporary() bool { return true }

// DoStream sends req for a body of any size. hc.Timeout normally covers
// reading the whole body, which makes it a limit on file size (GDK-1617,
// GDK-2135); here it limits silence instead: the wait for the headers, and
// each wait for more bytes. The time the caller spends between reads does not
// count. The caller closes the Body.
func DoStream(hc *http.Client, req *http.Request) (*http.Response, error) {
	limit := hc.Timeout
	if limit <= 0 {
		return hc.Do(req)
	}
	c := *hc
	c.Timeout = 0
	ctx, cancel := context.WithCancelCause(req.Context())
	timer := time.AfterFunc(limit, func() { cancel(errSilent{limit}) })
	res, err := c.Do(req.WithContext(ctx))
	timer.Stop()
	if err != nil {
		err = silence(ctx, err)
		cancel(nil)
		return nil, err
	}
	res.Body = &streamBody{ReadCloser: res.Body, ctx: ctx, cancel: cancel, timer: timer, limit: limit}
	return res, nil
}

type streamBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	timer  *time.Timer
	limit  time.Duration
}

func (b *streamBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.limit)
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF {
		err = silence(b.ctx, err)
	}
	return n, err
}

func (b *streamBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel(nil)
	return err
}

// silence names the limit that ended the exchange; the cancelled request
// itself only says "context canceled".
func silence(ctx context.Context, err error) error {
	var s errSilent
	if errors.As(context.Cause(ctx), &s) {
		return s
	}
	return err
}
