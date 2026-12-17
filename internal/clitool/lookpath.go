package clitool

import (
	"path/filepath"
	"strings"

	"github.com/midagedev/gadak/internal/config"
)

// NPMFallbackPaths is LookPath("npm") then these, first existing+executable
// wins. Same brew locations as contrib/raycast/src/gadak.ts GADAK_CANDIDATES,
// opposite direction (we are finding npm, not gadak).
//
// Owned here so `gadak raycast install` and the desktop catalog cannot drift.
var NPMFallbackPaths = []string{
	"/opt/homebrew/bin/npm",
	"/usr/local/bin/npm",
}

// RaycastExtDirName is the directory under the gadak home that holds the
// unpacked Raycast extension. Profile is ignored: one copy per home.
const RaycastExtDirName = "raycast-extension"

// LookPathThen is LookPath(name), then the first fallback that present
// reports. look and present are injected so tests can assert order without
// touching the host; both are required.
func LookPathThen(name string, fallbacks []string, look func(string) (string, error), present func(string) bool) (string, bool) {
	if p, err := look(name); err == nil && p != "" {
		return p, true
	}
	for _, c := range fallbacks {
		if present(c) {
			return c, true
		}
	}
	return "", false
}

// ResolveNPM is LookPath("npm"), then NPMFallbackPaths.
func ResolveNPM(look func(string) (string, error), present func(string) bool) (string, bool) {
	return LookPathThen("npm", NPMFallbackPaths, look, present)
}

// TailscaleFallbackPaths covers a serve started by launchd or a login item,
// whose PATH has no brew directory, and the app-only macOS install, which puts
// nothing on any PATH. Off macOS the package lands in /usr/bin.
var TailscaleFallbackPaths = []string{
	"/opt/homebrew/bin/tailscale",
	"/usr/local/bin/tailscale",
	"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
}

// ResolveTailscale is LookPath("tailscale"), then TailscaleFallbackPaths.
// look also answers for the absolute fallbacks, as exec.LookPath does.
func ResolveTailscale(look func(string) (string, error)) (string, bool) {
	return LookPathThen("tailscale", TailscaleFallbackPaths, look, func(p string) bool {
		_, err := look(p)
		return err == nil
	})
}

// NPMNotFoundDetail names every place ResolveNPM looks. Generated from
// NPMFallbackPaths so the wording cannot drift from the table.
func NPMNotFoundDetail() string {
	return "PATH, then " + strings.Join(NPMFallbackPaths, ", ")
}

// RaycastExtDir is $GADAK_HOME/raycast-extension (profile ignored).
// A DirFor error is returned: the install verb must not write to a guessed
// path. Catalog display that cannot fail should fall back at the call site.
func RaycastExtDir() (string, error) {
	base, err := config.DirFor("")
	if err != nil {
		return "", err
	}
	return filepath.Join(base, RaycastExtDirName), nil
}
