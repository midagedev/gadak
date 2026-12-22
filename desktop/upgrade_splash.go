package main

import (
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/store"
	"github.com/midagedev/gadak/internal/workspace"
)

// upgradeSplashFlag turns this process into the cache-upgrade notice: one
// small window with one sentence, no store, no server. See
// startUpgradeSplash for why it is a process of its own.
const upgradeSplashFlag = "--cache-upgrade-notice"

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
		HTML:            workspace.UpgradeNoticeHTML,
	})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		app.Quit()
		// Quit does nothing before Run has started the application, and the
		// parent can be done that soon: a refused rewrite closes the pipe at
		// once. The window would then stay up for good.
		time.Sleep(time.Second)
		os.Exit(0)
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
