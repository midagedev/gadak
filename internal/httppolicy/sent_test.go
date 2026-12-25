package httppolicy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// GDK-2134: only a request that went out is reported as possibly applied.
func TestDoWriteTellsUnansweredFromUnsent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()
	post := func(url string) error {
		req, err := http.NewRequest(http.MethodPost, url, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = DoWrite(&http.Client{Timeout: 100 * time.Millisecond}, req)
		return err
	}
	var un *UnansweredError
	if err := post(srv.URL); !errors.As(err, &un) {
		t.Errorf("a write the origin received and did not answer = %v, want UnansweredError", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + ln.Addr().String()
	ln.Close()
	if err := post(closed); err == nil || errors.As(err, &un) {
		t.Errorf("a refused connection = %v, want a plain error: nothing was sent", err)
	}
}

// The caller of TimeoutOnce asks for less only when the last attempt went out:
// an earlier one that did says nothing about a connection that then failed.
func TestTimeoutOnceTellsOfTheLastAttempt(t *testing.T) {
	ctx, last := TimeoutOnce(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := DoWrite(srv.Client(), req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if !last.TimedOut(errSilent{}) {
		t.Fatal("the request went out, so a timeout is the origin's")
	}
	unsent := &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) { return nil, errSilent{} })}
	if _, err := DoWrite(unsent, req); err == nil || last.TimedOut(err) {
		t.Errorf("err %v counts as the origin's timeout, but nothing was sent this time", err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func streamFrom(t *testing.T, limit time.Duration, h http.HandlerFunc) (*http.Response, error) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	return DoStream(&http.Client{Timeout: limit}, req)
}

// GDK-2135: a body that keeps coming is not cut at the client's timeout.
func TestDoStreamLimitsSilenceNotSize(t *testing.T) {
	const limit = 400 * time.Millisecond
	res, err := streamFrom(t, limit, func(w http.ResponseWriter, r *http.Request) {
		for range 12 {
			_, _ = w.Write(make([]byte, 100))
			w.(http.Flusher).Flush()
			time.Sleep(limit / 8)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	time.Sleep(limit + limit/4) // a slow reader is not a silent origin
	b, err := io.ReadAll(res.Body)
	if err != nil || len(b) != 1200 {
		t.Fatalf("read %d of 1200 bytes, err %v", len(b), err)
	}
}

func TestDoStreamEndsASilentExchange(t *testing.T) {
	const limit = 100 * time.Millisecond
	var ne net.Error
	if _, err := streamFrom(t, limit, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}); !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("no headers: err = %v, want a timeout", err)
	}
	res, err := streamFrom(t, limit, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("part"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if b, err := io.ReadAll(res.Body); string(b) != "part" || !errors.As(err, &ne) || !ne.Timeout() {
		t.Errorf("stalled body: read %q, err %v, want a timeout after the part that came", b, err)
	}
}

func TestDoStreamKeepsTheCallersCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:1", nil)
	if _, err := DoStream(&http.Client{Timeout: time.Minute}, req); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the caller's cancel", err)
	}
}
