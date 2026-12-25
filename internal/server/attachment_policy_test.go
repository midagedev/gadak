package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/midagedev/gadak/internal/attachcache"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

// GDK-2192: whoever attached the file also chose its type. Browsers ignore
// the case of a media type and read a list of two as the second one, so only
// a type that parses and is on the list may be shown on this origin.
func TestOnlyListedTypesAreShownInline(t *testing.T) {
	for ct, inline := range map[string]bool{
		"image/png": true, "Image/PNG": true, "image/jpeg": true, "image/webp; q=1": true,
		"video/mp4": true, "audio/mpeg": true, "application/pdf": true,
		"image/svg+xml": false, "image/SVG+xml": false, "Image/svg+XML; charset=utf-8": false,
		"image/png, text/html": false, "image/png; text/html": false, "video/mp4, text/html": false,
		"image/x-unknown": false, "text/html": false, "text/xml": false, "application/xhtml+xml": false, "": false,
	} {
		rec := httptest.NewRecorder()
		setAttachmentGuards(rec, ct)
		if got := rec.Header().Get("Content-Disposition") != "attachment"; got != inline {
			t.Errorf("%q: inline = %v, want %v", ct, got, inline)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%q: no nosniff", ct)
		}
		// Chromium does not open its PDF viewer in a sandboxed document.
		sandboxed := strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox")
		if want := ct != "application/pdf"; sandboxed != want {
			t.Errorf("%q: sandboxed = %v, want %v", ct, sandboxed, want)
		}
	}
}

// An origin's refusal is passed on with its body, and that body is as foreign
// as the file would have been.
func TestDeniedAttachmentBodyIsNotAPageOfThisOrigin(t *testing.T) {
	for _, ct := range []string{"text/html", "image/SVG+xml", ""} {
		db, _ := fixture(t)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Content-Type"] = nil
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("<html><script>1</script></html>"))
		}))
		dest, err := url.Parse(up.URL)
		if err != nil {
			t.Fatal(err)
		}
		saved := proxyClient
		proxyClient = &http.Client{Transport: rewriteLinearUploads{dest: dest}}
		seedLinearAttachment(t, db, "FIX-D1", "att-403", "https://uploads.linear.app/x.png")
		rec := get(t, New(db, &config.Config{}), apiBase+"FIX-D1/attachments/att-403/content/", nil)
		proxyClient = saved
		up.Close()
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%q: %d, want the origin's 403", ct, rec.Code)
		}
		h := rec.Header()
		if h.Get("Content-Disposition") != "attachment" || h.Get("X-Content-Type-Options") != "nosniff" ||
			!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || h.Get("Content-Type") == "" {
			t.Errorf("%q: headers %v", ct, h)
		}
	}
}

// The built-in tracker's own REST answers on the same origin as the app, with
// the type the uploader stated.
func TestOriginRESTAnswersAreSandboxed(t *testing.T) {
	h, cfg := builtInServer(t)
	c, err := origin.Client(cfg)
	if err != nil {
		t.Fatal(err)
	}
	key, err := c.CreateIssue(context.Background(), map[string]any{
		"project":   map[string]any{"key": origin.DefaultProjectKey},
		"summary":   "drawing",
		"issuetype": map[string]any{"name": "Task"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="a.svg"`},
		"Content-Type":        {"image/SVG+xml"},
	})
	fmt.Fprint(part, "<svg/>")
	mw.Close()
	req := testRequest(http.MethodPost, origin.RESTPrefix+"/rest/api/3/issue/"+key+"/attachments", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Atlassian-Token", "no-check")
	req.SetBasicAuth("a@example.com", "x")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var up []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &up); err != nil || len(up) != 1 {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	req = testRequest(http.MethodGet, origin.RESTPrefix+"/rest/api/3/attachment/content/"+up[0].ID, nil)
	req.SetBasicAuth("a@example.com", "x")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || rec.Code != http.StatusFound {
		t.Fatalf("content: %d %v", rec.Code, err)
	}
	// A plain link opens this one: no credential is asked for.
	file := loc.Path[strings.Index(loc.Path, "/file/"):]
	got := get(t, h, origin.RESTPrefix+file, nil)
	if got.Code != http.StatusOK {
		t.Fatalf("content: %d %s", got.Code, got.Body.String())
	}
	if csp := got.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Errorf("type %q, Content-Security-Policy = %q, want a sandbox", got.Header().Get("Content-Type"), csp)
	}
	if got.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Error("no nosniff")
	}
}

// GDK-2200: the page's id is what the wiki knows; "pages/" belongs to the
// cache key.
func TestOpeningAPageWarmsItsImages(t *testing.T) {
	db, cfg := fixturePages(t)
	if _, err := db.UpsertPages(context.Background(), []store.PageRecord{{
		Item: store.Item{ID: "confluence:100", SourceID: "confluence", Kind: "page", ExternalID: "100", Key: "100",
			Title: "p", BodyText: "p", CreatedAt: "2026-07-01T00:00:00.000Z", UpdatedAt: "2026-08-01T00:00:00.000Z"},
		Page: store.Page{SpaceKey: "PROD", Version: 2, Status: "current", BodyADF: json.RawMessage(`{"type":"doc","version":1,"content":[]}`)},
		Attachments: []store.Attachment{{ID: "confluence:a-1", ExternalID: "att-1", Filename: "d.png",
			MimeType: "image/png", Size: 8, CreatedAt: "2026-07-02T00:00:00.000Z"}},
	}}); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var paths []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.EscapedPath())
		mu.Unlock()
		if !strings.HasSuffix(r.URL.EscapedPath(), "/content/100/child/attachment/att-1/download") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("PNGBYTES"))
	}))
	defer up.Close()
	cfg.Site, cfg.Email, cfg.Token = up.URL, "dana@example.com", "token"
	cache, err := attachcache.New(t.TempDir(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := NewWithCache(db, cfg, cache)
	get(t, h, apiBase+"pages/100/", nil)
	h.s.jobsWG.Wait()
	ck, err := h.s.attachmentKeyOf(t.Context(), "100", "att-1", true)
	if err != nil || !h.s.cache.Has(ck) {
		t.Errorf("opening the page did not store its image; asked for %v", paths)
	}
}

// GDK-2199: another site's page must not show gadak in a frame and lead the
// user's clicks into it. The app frames its own dashboards, so 'self' stays.
func TestAnswersMayOnlyBeFramedByThisOrigin(t *testing.T) {
	h := GuardBrowser(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("<html></html>"))
	}), GuardExempts{}, nil)
	if got := get(t, h, "/", nil).Header().Get("Content-Security-Policy"); got != "frame-ancestors 'self'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
}
