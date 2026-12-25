package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
)

// browserGuard tests cover Host (DNS rebinding) and Origin (CSRF) checks
// wired into Handler.ServeHTTP before the mux. See browser_guard.go.

func TestGuardBrowserWrapsNext(t *testing.T) {
	var hit bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	h := GuardBrowser(next, nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/config.json", nil)
	req.Host = "attacker.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	if got := decode[map[string]string](t, rec)["error"]; got != "forbidden_host" {
		t.Fatalf("error %q, want forbidden_host", got)
	}
	if hit {
		t.Fatal("next handler ran for forbidden host")
	}

	hit = false
	req2 := httptest.NewRequest(http.MethodGet, "/config.json", nil)
	req2.Host = "127.0.0.1"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("loopback status %d, want 200; body %s", rec2.Code, rec2.Body.String())
	}
	if !hit {
		t.Fatal("next handler did not run for loopback host")
	}
}

func TestBrowserGuardForbiddenOrigin(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{}) // no credential → past the guard would be 409

	req := httptest.NewRequest(http.MethodPost, apiBase+"NMB-1/comment/", nil)
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	if got := decode[map[string]string](t, rec)["error"]; got != "forbidden_origin" {
		t.Fatalf("error %q, want forbidden_origin", got)
	}
}

// Every method that changes something, not only POST.
func TestBrowserGuardForbidsAnotherSitesWrites(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		req := httptest.NewRequest(method, apiBase+"watches/NMB-1/", nil)
		req.Host = "127.0.0.1:7777"
		req.Header.Set("Origin", "https://evil.example")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "forbidden_origin") {
			t.Errorf("%s from another site → %d %s", method, rec.Code, rec.Body.String())
		}
	}
}

func TestBrowserGuardMatchingOriginAllowed(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	req := httptest.NewRequest(http.MethodPost, apiBase+"NMB-1/comment/", nil)
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Origin", "http://127.0.0.1:7777")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusForbidden {
		t.Fatalf("matching Origin got 403: %s", rec.Body.String())
	}
	// No credential → existing write path answers 409, not a guard rejection.
	if rec.Code == http.StatusOK {
		t.Fatalf("unexpected 200 without credential: %s", rec.Body.String())
	}
}

func TestBrowserGuardNullOriginForbidden(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	req := httptest.NewRequest(http.MethodPost, apiBase+"NMB-1/comment/", nil)
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Origin", "null")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	if got := decode[map[string]string](t, rec)["error"]; got != "forbidden_origin" {
		t.Fatalf("error %q, want forbidden_origin", got)
	}
}

func TestBrowserGuardForbiddenHost(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)

	req := httptest.NewRequest(http.MethodGet, apiBase+"bootstrap/", nil)
	req.Host = "attacker.example.com"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	if got := decode[map[string]string](t, rec)["error"]; got != "forbidden_host" {
		t.Fatalf("error %q, want forbidden_host", got)
	}
}

func TestBrowserGuardAllowedHosts(t *testing.T) {
	db, cfg := fixture(t)
	h := New(db, cfg)

	for _, host := range []string{
		"localhost:7777",
		"127.0.0.1:7777",
		"[::1]:7777",
		"192.168.0.5:7777",
	} {
		t.Run(host, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, apiBase+"bootstrap/", nil)
			req.Host = host
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code == http.StatusForbidden {
				t.Fatalf("Host %q got 403: %s", host, rec.Body.String())
			}
			if rec.Code < 200 || rec.Code >= 300 {
				// bootstrap is 200 on a healthy mirror; accept any 2xx.
				t.Fatalf("Host %q status %d (want 2xx): %s", host, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestBrowserGuardNoOriginAllowed(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	// curl / CLI: no Origin header.
	req := httptest.NewRequest(http.MethodPost, apiBase+"NMB-1/comment/", nil)
	req.Host = "127.0.0.1:7777"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusForbidden {
		t.Fatalf("POST without Origin got 403: %s", rec.Body.String())
	}
	// Reach the real handler (credential_required without a token).
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v body %s", err, rec.Body.String())
	}
	if body["error"] == "forbidden_origin" || body["error"] == "forbidden_host" {
		t.Fatalf("guard rejected curl-like POST: %v", body)
	}
}

// A custom-scheme origin is an app's webview, and no app has a page on this
// serve: a write from one is refused like any other site's.
func TestBrowserGuardCustomSchemeOriginForbidden(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	for _, origin := range []string{
		"tauri://localhost",
		"tauri://evil.example",
		"tauri://localhost:8080",
	} {
		req := httptest.NewRequest(http.MethodPost, apiBase+"NMB-1/comment/", nil)
		req.Host = "127.0.0.1:7777"
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusForbidden {
			t.Fatalf("Origin %q: status %d, want 403; body %s", origin, rec.Code, rec.Body.String())
		}
	}
}

// A WebSocket handshake is a GET, so the method test alone waves it through —
// and browsers do not apply the same-origin policy to WebSocket connections,
// which makes Origin the only check that can stop a hostile tab from opening
// a socket against a host this guard allows on purpose. These three cover the
// axis before the v0.18 terminal pane (GDK-855) puts anything on the far end.
func TestBrowserGuardWebSocketForeignOriginForbidden(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	req := httptest.NewRequest(http.MethodGet, apiBase+"NMB-1/", nil)
	req.Host = "gadak.localhost:7777"
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Upgrade", "websocket")
	// Real handshakes rarely send a bare "Upgrade" here.
	req.Header.Set("Connection", "keep-alive, Upgrade")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403; body %s", rec.Code, rec.Body.String())
	}
	if got := decode[map[string]string](t, rec)["error"]; got != "forbidden_origin" {
		t.Fatalf("error %q, want forbidden_origin", got)
	}
}

func TestBrowserGuardWebSocketMatchingOriginAllowed(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	req := httptest.NewRequest(http.MethodGet, apiBase+"NMB-1/", nil)
	req.Host = "gadak.localhost:7777"
	req.Header.Set("Origin", "http://gadak.localhost:7777")
	req.Header.Set("Upgrade", "WebSocket") // token is case-insensitive
	req.Header.Set("Connection", "Upgrade")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusForbidden {
		t.Fatalf("same-origin handshake got 403: %s", rec.Body.String())
	}
}

// A plain GET must not become origin-checked by this change: the browser
// sends Origin on plenty of ordinary reads, and rejecting those would break
// the app itself.
func TestBrowserGuardPlainGetForeignOriginStillAllowed(t *testing.T) {
	db, _ := fixture(t)
	h := New(db, &config.Config{})

	req := httptest.NewRequest(http.MethodGet, apiBase+"NMB-1/", nil)
	req.Host = "gadak.localhost:7777"
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code == http.StatusForbidden {
		t.Fatalf("plain GET with foreign Origin got 403: %s", rec.Body.String())
	}
}
