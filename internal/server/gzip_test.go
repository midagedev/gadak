package server

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func gzipServe(t *testing.T, h http.HandlerFunc, hdr map[string]string) *http.Response {
	t.Helper()
	srv := httptest.NewServer(Gzip(h))
	t.Cleanup(srv.Close)
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	// DisableCompression: the test reads the wire, not what the transport
	// would transparently inflate.
	res, err := (&http.Client{Transport: &http.Transport{DisableCompression: true}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestGzipCompressesALargeJSONBody(t *testing.T) {
	big := `{"issues":"` + strings.Repeat("payload ", 4000) + `"}`
	res := gzipServe(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"issues": strings.Repeat("payload ", 4000)})
	}, map[string]string{"Accept-Encoding": "gzip"})
	if got := res.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if !strings.Contains(res.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", res.Header.Get("Vary"))
	}
	raw, _ := io.ReadAll(res.Body)
	if len(raw) > len(big)/10 {
		t.Fatalf("wire body is %d bytes for a %d-byte document — not compressed", len(raw), len(big))
	}
	zr, err := gzip.NewReader(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if strings.TrimSpace(string(plain)) != big {
		t.Fatalf("inflated body differs from what the handler wrote (%d vs %d bytes)", len(plain), len(big))
	}
}

func TestGzipLeavesEverythingElseAlone(t *testing.T) {
	big := strings.Repeat("x", 8000)
	cases := []struct {
		name string
		hdr  map[string]string
		h    http.HandlerFunc
		want string
	}{
		{"client did not ask", nil, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]string{"v": big})
		}, `{"v":"` + big + `"}`},
		{"small JSON", map[string]string{"Accept-Encoding": "gzip"}, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 404, map[string]string{"error": "not_found"})
		}, `{"error":"not_found"}`},
		{"not JSON", map[string]string{"Accept-Encoding": "gzip"}, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, big)
		}, big},
		{"range request", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-10"}, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]string{"v": big})
		}, `{"v":"` + big + `"}`},
		{"gzip refused with q=0", map[string]string{"Accept-Encoding": "gzip;q=0, identity"}, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]string{"v": big})
		}, `{"v":"` + big + `"}`},
	}
	for _, tc := range cases {
		res := gzipServe(t, tc.h, tc.hdr)
		if enc := res.Header.Get("Content-Encoding"); enc != "" {
			t.Errorf("%s: Content-Encoding = %q, want none", tc.name, enc)
		}
		body, _ := io.ReadAll(res.Body)
		if strings.TrimSpace(string(body)) != tc.want {
			t.Errorf("%s: body is %d bytes, want the %d the handler wrote", tc.name, len(body), len(tc.want))
		}
	}
	// The status survives the held-back path.
	if res := gzipServe(t, cases[1].h, cases[1].hdr); res.StatusCode != 404 {
		t.Errorf("small JSON status = %d, want 404", res.StatusCode)
	}
}

func TestGzipBodylessStatusesKeepTheirHeaders(t *testing.T) {
	res := gzipServe(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v7"`)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotModified)
	}, map[string]string{"Accept-Encoding": "gzip"})
	if res.StatusCode != http.StatusNotModified || res.Header.Get("ETag") != `"v7"` || res.Header.Get("Content-Encoding") != "" {
		t.Fatalf("304: status %d, ETag %q, Content-Encoding %q", res.StatusCode, res.Header.Get("ETag"), res.Header.Get("Content-Encoding"))
	}
}

// A handler that flushes mid-body (an event stream that happens to be JSON
// lines) gets its bytes on the wire at the flush, not at the end.
func TestGzipFlushSendsWhatIsHeld(t *testing.T) {
	release := make(chan struct{})
	res := gzipServe(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"tick":1}`+"\n")
		w.(http.Flusher).Flush()
		<-release
	}, map[string]string{"Accept-Encoding": "gzip"})
	buf := make([]byte, 11)
	if _, err := io.ReadFull(res.Body, buf); err != nil {
		t.Fatalf("first line did not arrive before the handler finished: %v", err)
	}
	close(release)
	if string(buf) != `{"tick":1}`+"\n" {
		t.Fatalf("flushed bytes = %q", buf)
	}
}

// The bundle is served by http.ServeContent, which sets a Content-Length the
// compressed body no longer matches and answers conditional requests itself.
func TestGzipCompressesTheBundleAndKeepsConditionalRequests(t *testing.T) {
	js := strings.Repeat("export const answer = 42;\n", 2000)
	h := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"bundle-1"`)
		http.ServeContent(w, r, "index.js", time.Time{}, strings.NewReader(js))
	}
	res := gzipServe(t, h, map[string]string{"Accept-Encoding": "gzip"})
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("a %d-byte script went out with Content-Encoding %q (type %q)", len(js), res.Header.Get("Content-Encoding"), res.Header.Get("Content-Type"))
	}
	// ServeContent set Content-Length to the script's own size. Whatever
	// length goes out now (the server adds one for a short body) must not
	// be that one: a client would wait for bytes that never come.
	if cl := res.Header.Get("Content-Length"); cl == strconv.Itoa(len(js)) {
		t.Fatalf("Content-Length %s is the uncompressed size, sent with a gzip body", cl)
	}
	zr, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if plain, _ := io.ReadAll(zr); string(plain) != js {
		t.Fatalf("inflated script is %d bytes, want %d", len(plain), len(js))
	}
	again := gzipServe(t, h, map[string]string{"Accept-Encoding": "gzip", "If-None-Match": `"bundle-1"`})
	if again.StatusCode != http.StatusNotModified || again.Header.Get("Content-Encoding") != "" {
		t.Fatalf("conditional request: status %d, Content-Encoding %q, want 304 and none", again.StatusCode, again.Header.Get("Content-Encoding"))
	}
}

// The API handler itself does not compress: the desktop app mounts it
// in-process behind the webview's URL scheme, where nothing inflates.
func TestAPIHandlerItselfNeverCompresses(t *testing.T) {
	db, cfg := fixture(t)
	rec := get(t, New(db, cfg), apiBase+"bootstrap/", map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK {
		t.Fatalf("bootstrap status %d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("the API handler answered with Content-Encoding %q — only a network listener may compress", enc)
	}
}

// An attachment the origin breaks off halfway must not arrive as a complete
// file: the length the origin promised is what tells the browser.
func TestGzipLeavesAStreamedAttachmentItsLength(t *testing.T) {
	res := gzipServe(t, func(w http.ResponseWriter, r *http.Request) {
		upstream := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/json"}, "Content-Length": {"9000"}},
			Body:       io.NopCloser(strings.NewReader(strings.Repeat("x", 5000))),
		}
		streamOriginResponse(w, r, upstream, false)
	}, map[string]string{"Accept-Encoding": "gzip"})
	if enc := res.Header.Get("Content-Encoding"); enc != "" {
		t.Fatalf("Content-Encoding = %q on attachment bytes, want none", enc)
	}
	if body, err := io.ReadAll(res.Body); err == nil {
		t.Fatalf("5000 of 9000 bytes read as a complete file (%d bytes, no error)", len(body))
	}
}
