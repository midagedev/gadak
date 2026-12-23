package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/confluence/cloudtest"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
)

// The whole path against a Confluence stand-in: the multipart upload is what
// the site requires, the page is re-read, and the mirror lists the file.
func TestPageAttachUploadsAndMirrors(t *testing.T) {
	stored := map[string]string{}
	rows := func() []map[string]any {
		out := []map[string]any{}
		for name := range stored {
			out = append(out, map[string]any{"id": "att-" + name, "title": name,
				"extensions": map[string]any{"mediaType": "image/png", "fileSize": len(stored[name])}})
		}
		return out
	}
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /wiki/rest/api/content/200":
			_ = json.NewEncoder(w).Encode(cliWikiFullPage("200", cliWikiPage{Title: "Plain page", ADF: cliWikiSimpleADF, Ver: 1}))
		case "GET /wiki/rest/api/content/200/child/attachment":
			_ = json.NewEncoder(w).Encode(map[string]any{"results": rows()})
		case "POST /wiki/rest/api/content/200/child/attachment":
			if r.Header.Get("X-Atlassian-Token") != "no-check" {
				http.Error(w, "XSRF check failed", http.StatusForbidden)
				return
			}
			f, h, err := r.FormFile("file")
			if err != nil {
				t.Errorf("upload is not a multipart field named file: %v", err)
				return
			}
			if _, dup := stored[h.Filename]; dup {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"message":"same file name as an existing attachment"}`)
				return
			}
			if ct := h.Header.Get("Content-Type"); ct != "image/png" {
				t.Errorf("part Content-Type = %q, want image/png", ct)
			}
			b, _ := io.ReadAll(f)
			stored[h.Filename] = string(b)
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []map[string]any{{"id": "att-" + h.Filename, "title": h.Filename}}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{}})
		}
	})))
	t.Cleanup(srv.Close)
	mirror(t, srv.URL)
	db, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSource(t.Context(), store.Source{ID: syncer.ConfluenceSourceID, Kind: "confluence"}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.png"), filepath.Join(dir, "b.png")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("bytes of "+filepath.Base(p)), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	out, err := capture(t, func() error { return cmdPage([]string{"attach", "200", a}) })
	if err != nil {
		t.Fatalf("page attach: %v", err)
	}
	if out != "200\t+ a.png\n" || stored["a.png"] != "bytes of a.png" {
		t.Fatalf("stdout %q, stored %q", out, stored["a.png"])
	}

	// b lands, the repeated a is the site's refusal, and it names both.
	_, err = capture(t, func() error { return cmdPage([]string{"attach", "200", b, a}) })
	if err == nil || !strings.Contains(err.Error(), "same file name") || !strings.Contains(err.Error(), "landed: b.png") {
		t.Fatalf("a duplicate name = %v, want the site's reason and what landed", err)
	}
	out, err = capture(t, func() error {
		return cmdSQL([]string{"--no-header", "select a.filename from attachments a join items i on i.id = a.item_id where i.kind = 'page' order by 1"})
	})
	if err != nil || out != "a.png\nb.png\n" {
		t.Fatalf("mirrored attachments = %q, %v", out, err)
	}
}

func TestPageAttachRefusals(t *testing.T) {
	meHome(t)
	file := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := capture(t, func() error { return cmdInit([]string{"--local", "--json"}) }); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		run  func() error
		want string
	}{
		{"an issue key on the page verb", func() error { return cmdPage([]string{"attach", "STD-1", file}) }, "gadak attach <KEY>"},
		{"a page id on the issue verb", func() error { return cmdAttach([]string{"12345", file}) }, "gadak page attach 12345"},
		{"the built-in wiki", func() error { return cmdPage([]string{"attach", "20001", file}) }, "built-in tracker's wiki"},
	} {
		if _, err := capture(t, c.run); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}
