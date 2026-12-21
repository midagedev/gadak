package main

import (
	"io"
	"log"
	"os"
	"os/exec"
	"slices"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
)

// upgradeSplashFlag turns this process into the cache-upgrade notice: one
// small window with one sentence, no store, no server. See
// startUpgradeSplash for why it is a process of its own.
const upgradeSplashFlag = "--cache-upgrade-notice"

// upgradeSplashHTML picks its sentence by the webview's own language, so
// the notice needs no i18n catalog (that lives in the web bundle, behind the
// store this window exists to wait for).
const upgradeSplashHTML = `<!doctype html><meta charset="utf-8">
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

// runUpgradeSplashIfRequested is the child half. It shows the notice until
// its stdin closes — the parent holds the other end, so the window goes
// away when the parent is done and also when the parent dies.
func runUpgradeSplashIfRequested(args []string) bool {
	if !slices.Contains(args, upgradeSplashFlag) {
		return false
	}
	app := application.New(application.Options{
		Name: "Gadak",
		Mac: application.MacOptions{
			// No second Dock icon beside the app that is starting.
			ActivationPolicy: application.ActivationPolicyAccessory,
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:           "Gadak",
		Width:           460,
		Height:          190,
		DisableResize:   true,
		AlwaysOnTop:     true,
		InitialPosition: application.WindowCentered,
		HTML:            upgradeSplashHTML,
	})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		app.Quit()
	}()
	if err := app.Run(); err != nil {
		log.Printf("cache-upgrade notice: %v", err)
	}
	return true
}

// startUpgradeSplash puts the notice up when opening the store is about to
// run the one-time rewrite (store.RewritePending), and returns the function
// that takes it down. Otherwise it does nothing and returns a no-op.
//
// The store opens before application.New — the handler, the registry and the
// single-instance ordering (GDK-658) are all built on it — so for the length
// of the rewrite this process has no window to draw in. A second process
// has: the same executable under upgradeSplashFlag. It touches no store, so
// nothing it does can hold the migration up, and every failure here is
// swallowed — a missing notice must never cost the boot.
func startUpgradeSplash() (stop func()) {
	stop = func() {}
	path, err := config.DBPath()
	if err != nil || !store.RewritePending(path) {
		return stop
	}
	exe, err := os.Executable()
	if err != nil {
		return stop
	}
	cmd := exec.Command(exe, upgradeSplashFlag)
	hold, err := cmd.StdinPipe()
	if err != nil {
		return stop
	}
	if err := cmd.Start(); err != nil {
		log.Printf("cache-upgrade notice: %v", err)
		return stop
	}
	log.Printf("cache-upgrade notice shown (pid %d)", cmd.Process.Pid)
	return func() {
		_ = hold.Close()
		go func() { _ = cmd.Wait() }()
	}
}
