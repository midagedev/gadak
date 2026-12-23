package httppolicy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A write behind a redirecting address used to arrive as a GET, answer 200,
// and write nothing.
func TestKeepMethodRefusesAWriteTurnedIntoARead(t *testing.T) {
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) { got = append(got, r.Method) })
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusMovedPermanently)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &http.Client{CheckRedirect: KeepMethod}

	res, err := c.Get(srv.URL + "/old")
	if err != nil {
		t.Fatalf("a read follows the redirect: %v", err)
	}
	res.Body.Close()
	_, err = c.Post(srv.URL+"/old", "application/json", strings.NewReader("{}"))
	if err == nil || !strings.Contains(err.Error(), "use that address as the site") {
		t.Errorf("POST err = %v, want the refusal", err)
	}
	if len(got) != 1 {
		t.Errorf("the target saw %v, want one GET", got)
	}
}

func TestUploadClientOutlivesTheRequestTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	slow := func() io.Reader {
		r, w := io.Pipe()
		go func() { time.Sleep(200 * time.Millisecond); _, _ = w.Write([]byte("x")); w.Close() }()
		return r
	}
	hc := &http.Client{Timeout: 50 * time.Millisecond, CheckRedirect: KeepMethod}
	if res, err := hc.Post(srv.URL, "text/plain", slow()); err == nil {
		res.Body.Close()
		t.Fatal("the slow body fit the request timeout; the test proves nothing")
	}
	up := UploadClient(hc)
	res, err := up.Post(srv.URL, "text/plain", slow())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	res.Body.Close()
	if up.Timeout != UploadTimeout || hc.Timeout != 50*time.Millisecond || up.CheckRedirect == nil {
		t.Errorf("upload client = %+v, source timeout %v", up, hc.Timeout)
	}
}

// A configured timeout longer than UploadTimeout is not cut down to it, and
// no limit stays no limit.
func TestUploadClientNeverShortensTheTimeout(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		time.Minute:       UploadTimeout,
		2 * UploadTimeout: 2 * UploadTimeout,
		0:                 0,
	} {
		if got := UploadClient(&http.Client{Timeout: in}).Timeout; got != want {
			t.Errorf("UploadClient(%s) timeout = %s, want %s", in, got, want)
		}
	}
}
