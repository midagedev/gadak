package server

import (
	"bufio"
	"compress/gzip"
	"net"
	"net/http"
	"strings"
	"sync"
)

// gzipMin is the smallest body worth compressing: under it the gzip
// frame and the CPU cost more than the bytes saved.
const gzipMin = 1024

var gzipPool = sync.Pool{New: func() any {
	// BestSpeed: measured on an 8,000-issue bootstrap, 10.4 MB became 1.27 MB
	// in 24 ms. Higher levels buy a few percent for several times the time.
	zw, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return zw
}}

// Gzip compresses text responses — the API's JSON and the web bundle — for a
// client that asked for gzip. Everything went out uncompressed: the first
// load of an 8,000-issue cache is 10.4 MB of JSON and the bundle another
// megabyte of JavaScript, which is nothing on loopback and most of the wait
// over a tailnet or a phone connection — and a paired gadak's sync reads the
// same routes.
//
// It wraps a network listener's handler, not the API handler itself. The
// desktop app mounts the API in-process behind the webview's own URL scheme,
// where nothing inflates a Content-Encoding; compression is a property of
// the wire and stays with the code that owns one.
//
// Only the types in gzipTypes, and only once the body passes gzipMin.
// Images, event streams and upgraded connections go through untouched: the
// decision is made from the handler's own Content-Type, and anything else is
// never buffered. So does a response marked no-transform, which is how the
// attachment routes keep the origin's length on what they stream.
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponse{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

// gzipTypes are the media types worth compressing. Matched on the type
// alone, parameters ignored.
var gzipTypes = map[string]bool{
	"application/json":       true,
	"text/javascript":        true,
	"application/javascript": true,
	"text/css":               true,
	"text/html":              true,
	"image/svg+xml":          true,
}

func gzipType(contentType string) bool {
	mt, _, _ := strings.Cut(contentType, ";")
	return gzipTypes[strings.ToLower(strings.TrimSpace(mt))]
}

func acceptsGzip(r *http.Request) bool {
	if r.Method == http.MethodHead || r.Header.Get("Upgrade") != "" || r.Header.Get("Range") != "" {
		return false
	}
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		enc, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(enc), "gzip") && strings.TrimSpace(q) != "q=0" {
			return true
		}
	}
	return false
}

// gzipResponse holds a compressible body back until it is known to pass gzipMin,
// then either compresses the rest of the response or lets it through as it
// was written.
type gzipResponse struct {
	http.ResponseWriter
	status  int
	decided bool // the header has gone out, compressed or not
	plain   bool // not JSON, or already encoded: straight through
	buf     []byte
	zw      *gzip.Writer
}

func (g *gzipResponse) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipResponse) WriteHeader(status int) {
	if g.status != 0 {
		return
	}
	g.status = status
	h := g.Header()
	bodyless := status == http.StatusNoContent || status == http.StatusNotModified || status < 200
	if bodyless || h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" || !gzipType(h.Get("Content-Type")) ||
		strings.Contains(h.Get("Cache-Control"), "no-transform") {
		g.passThrough()
	}
}

// passThrough sends the header as the handler set it and stops buffering.
func (g *gzipResponse) passThrough() {
	if g.decided {
		return
	}
	g.decided, g.plain = true, true
	g.ResponseWriter.WriteHeader(g.status)
}

func (g *gzipResponse) Write(p []byte) (int, error) {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.plain {
		return g.ResponseWriter.Write(p)
	}
	if g.zw != nil {
		return g.zw.Write(p)
	}
	g.buf = append(g.buf, p...)
	if len(g.buf) < gzipMin {
		return len(p), nil
	}
	h := g.Header()
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Del("Content-Length")
	g.decided = true
	g.ResponseWriter.WriteHeader(g.status)
	g.zw = gzipPool.Get().(*gzip.Writer)
	g.zw.Reset(g.ResponseWriter)
	if _, err := g.zw.Write(g.buf); err != nil {
		return 0, err
	}
	g.buf = nil
	return len(p), nil
}

// finish runs when the handler returns: close the gzip stream, or send a
// body that never reached gzipMin as it was written.
func (g *gzipResponse) finish() {
	switch {
	case g.zw != nil:
		_ = g.zw.Close()
		g.zw.Reset(nil)
		gzipPool.Put(g.zw)
		g.zw = nil
	case g.status != 0 && !g.decided:
		g.decided = true
		g.ResponseWriter.WriteHeader(g.status)
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf)
		}
	}
}

// Flush is asked for by streaming handlers. A JSON body still being held
// back is sent as it is — a handler that flushes wants bytes on the wire now.
func (g *gzipResponse) Flush() {
	if g.status == 0 {
		g.WriteHeader(http.StatusOK)
	}
	if g.zw != nil {
		_ = g.zw.Flush()
	} else if !g.decided {
		g.passThrough()
		if len(g.buf) > 0 {
			_, _ = g.ResponseWriter.Write(g.buf)
			g.buf = nil
		}
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack hands an upgraded connection over untouched. acceptsGzip already
// keeps Upgrade requests out; this is for a handler that hijacks anyway.
func (g *gzipResponse) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	g.decided, g.plain = true, true
	return http.NewResponseController(g.ResponseWriter).Hijack()
}
