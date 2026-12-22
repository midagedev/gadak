package workspace

import (
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
)

// UpgradeNoticeHTML is the page shown while a cache is reorganised once for
// this version. The desktop app draws it in a window of its own before its
// boot workspace opens; the registry answers it for every other workspace.
// It picks its sentence by the browser's own language: the i18n catalog
// lives in the web bundle, behind the store this page exists to wait for.
const UpgradeNoticeHTML = `<!doctype html><meta charset="utf-8">
<style>
  :root { color-scheme: light dark }
  html, body { height:100%; margin:0 }
  body { display:flex; flex-direction:column; align-items:center; justify-content:center;
         gap:14px; padding:0 36px; text-align:center;
         font:14px/1.55 -apple-system, "Segoe UI", system-ui, sans-serif;
         background:Canvas; color:CanvasText; -webkit-user-select:none; user-select:none }
  h1 { font-size:15px; font-weight:600; margin:0 }
  h1, p { word-break:keep-all; text-wrap:balance }
  p { margin:0; opacity:.72 }
  .bar { width:180px; height:3px; border-radius:2px; overflow:hidden; background:color-mix(in srgb, CanvasText 14%, transparent) }
  .bar i { display:block; width:40%; height:100%; border-radius:2px; background:CanvasText; opacity:.55;
           animation:slide 1.4s ease-in-out infinite }
  @keyframes slide { from { transform:translateX(-100%) } to { transform:translateX(250%) } }
  @media (prefers-reduced-motion: reduce) { .bar i { animation:none; width:100% } }
</style>
<h1 id="h"></h1><div class="bar"><i></i></div><p id="p"></p>
<script>
  const t = {
    en: ["Reorganising the cache for this version", "This happens once and can take a minute. Gadak opens when it is done."],
    ko: ["이 버전에 맞게 캐시를 재구성하고 있습니다", "한 번만 하는 작업이고 1분쯤 걸릴 수 있습니다. 끝나면 Gadak이 열립니다."],
    ja: ["このバージョンに合わせてキャッシュを再構成しています", "一度だけの処理で、1分ほどかかることがあります。終わるとGadakが開きます。"],
  }
  const m = t[(navigator.language || "en").slice(0, 2)] || t.en
  document.getElementById("h").textContent = m[0]
  document.getElementById("p").textContent = m[1]
</script>`

// upgradeNoticeReload asks again until the workspace itself answers. A reload
// keeps the fragment, so a deep link into the workspace survives the wait.
const upgradeNoticeReload = `
<script>setTimeout(() => location.reload(), 1500)</script>`

// rewritePending is store.RewritePending; a test replaces it, because the
// real one only answers true for a mirror of hundreds of megabytes.
var rewritePending = store.RewritePending

// serveUpgradeNotice answers a page load of a workspace whose cache is being
// reorganised, or is about to be, and reports whether it did. Opening such a
// mirror takes up to minutes, and the page that would say so is behind it, so
// the open runs on its own and the browser gets the notice instead (GDK-2110).
//
// Only page loads: an API caller has asked for data and waits as before.
// When the open fails, the next page load goes on to Get and reports it;
// without that a failing cache would show "reorganising" for ever.
func (r *Registry) serveUpgradeNotice(w http.ResponseWriter, req *http.Request, name string) bool {
	if req.Method != http.MethodGet || !strings.Contains(req.Header.Get("Accept"), "text/html") {
		return false
	}
	if !r.beginRewrite(name) {
		return false
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, UpgradeNoticeHTML+upgradeNoticeReload)
	return true
}

// beginRewrite reports whether name is being reorganised, starting that when
// it is due and nothing has.
func (r *Registry) beginRewrite(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.entries[name] != nil {
		return false
	}
	if r.rewriting[name] {
		return true
	}
	if r.rewriteFailed[name] {
		delete(r.rewriteFailed, name)
		return false
	}
	path, err := config.DBPathFor(name)
	if err != nil || !rewritePending(path) {
		return false
	}
	r.setRewritingLocked(name)
	go func() {
		_, err := r.Get(name)
		r.mu.Lock()
		delete(r.rewriting, name)
		if err != nil {
			if r.rewriteFailed == nil {
				r.rewriteFailed = map[string]bool{}
			}
			r.rewriteFailed[name] = true
		}
		r.mu.Unlock()
		if err != nil {
			log.Printf("workspace %s unavailable: %v", name, err)
		}
	}()
	return true
}

// markRewrite records, before the store opens, that this open reorganises the
// cache, whoever asked for it: background sync often gets there before a
// page does. The file cannot answer that later, because it already carries
// the new version while it is being compacted. open clears the mark.
func (r *Registry) markRewrite(name string) {
	path, err := config.DBPathFor(name)
	if err != nil || !rewritePending(path) {
		return
	}
	r.mu.Lock()
	r.setRewritingLocked(name)
	r.mu.Unlock()
}

func (r *Registry) setRewritingLocked(name string) {
	if r.rewriting == nil {
		r.rewriting = map[string]bool{}
	}
	r.rewriting[name] = true
}
