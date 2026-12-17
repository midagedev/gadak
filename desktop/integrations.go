package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/midagedev/gadak/internal/hostenv"
	"github.com/midagedev/gadak/internal/integrations"
)

// installGate allows one in-flight install per catalog id (process-local).
var installGate = struct {
	mu     sync.Mutex
	active map[string]struct{}
}{active: map[string]struct{}{}}

func handleIntegrationsGET(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"items": integrations.List()})
}

func handleIntegrationsInstall(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// ?force=1 is the second tap of the armed confirm on a conflict skill
	// row's Replace (GDK-1535): the classifier called the copy someone else's
	// and the user said overwrite anyway. InstallArgsForce appends one
	// --force for skill rows and leaves every other row's argv unchanged.
	var args []string
	var ok bool
	if r.URL.Query().Get("force") == "1" {
		args, ok = integrations.InstallArgsForce(id)
	} else {
		args, ok = integrations.InstallArgs(id)
	}
	if !ok {
		http.Error(w, `{"error":"unknown_integration"}`, http.StatusNotFound)
		return
	}
	if !beginInstall(id) {
		http.Error(w, `{"error":"install_in_progress"}`, http.StatusConflict)
		return
	}
	defer endInstall(id)

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	cli, err := resolveDesktopCLI()
	if err != nil {
		writeInstallLine(w, nil, err.Error())
		writeInstallLine(w, nil, "exit=127")
		return
	}
	runInstallCLI(w, cli, args)
}

func beginInstall(id string) bool {
	installGate.mu.Lock()
	defer installGate.mu.Unlock()
	if _, ok := installGate.active[id]; ok {
		return false
	}
	installGate.active[id] = struct{}{}
	return true
}

func endInstall(id string) {
	installGate.mu.Lock()
	delete(installGate.active, id)
	installGate.mu.Unlock()
}

// resolveDesktopCLI is the bundled gadak used to run install verbs.
// Order: GADAK_DESKTOP_CLI (test override, exclusive), then the
// candidates next to this executable (macOS app-bundle Resources/bin,
// Windows portable sibling gadak.exe), LookPath("gadak"),
// /opt/homebrew/bin/gadak, /usr/local/bin/gadak, the login shell's PATH.
func resolveDesktopCLI() (string, error) {
	if p := os.Getenv("GADAK_DESKTOP_CLI"); p != "" {
		if desktopCLIOK(p) {
			return p, nil
		}
		return "", fmt.Errorf("gadak CLI not found at GADAK_DESKTOP_CLI=%s", p)
	}
	if exe, err := os.Executable(); err == nil {
		for _, p := range desktopCLICandidates(filepath.Dir(exe), runtime.GOOS) {
			if desktopCLIOK(p) {
				return p, nil
			}
		}
	}
	if p, err := exec.LookPath("gadak"); err == nil && p != "" {
		return p, nil
	}
	for _, p := range []string{"/opt/homebrew/bin/gadak", "/usr/local/bin/gadak"} {
		if desktopCLIOK(p) {
			return p, nil
		}
	}
	// Last, because it may run the login shell: asdf, nix, ~/.local/bin.
	if p, err := hostenv.LookPath("gadak"); err == nil && p != "" {
		return p, nil
	}
	return "", fmt.Errorf("gadak CLI not found")
}

// desktopCLICandidates is every path we try next to the desktop executable
// before falling back to PATH. goos is explicit so tests can pin the
// Windows sibling without running there.
func desktopCLICandidates(exeDir, goos string) []string {
	out := []string{filepath.Join(exeDir, "..", "Resources", "bin", "gadak")}
	if goos == "windows" {
		out = append(out, filepath.Join(exeDir, "gadak.exe"), filepath.Join(exeDir, "gadak"))
	} else {
		out = append(out, filepath.Join(exeDir, "gadak"))
	}
	return out
}

func desktopCLIOK(p string) bool {
	return desktopCLIOKFor(p, runtime.GOOS)
}

func desktopCLIOKFor(p, goos string) bool {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return fi.Mode()&0o111 != 0
}

func runInstallCLI(w http.ResponseWriter, cli string, args []string) {
	// No request context: a dropped client must not kill the installer
	// (a half-written raycast-extension is worse than a finished orphan).
	cmd := exec.Command(cli, args...)
	// The row found its tool on the login shell's PATH; the command it offers
	// has to look there too.
	cmd.Env = hostenv.Environ()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		writeInstallLine(w, nil, err.Error())
		writeInstallLine(w, nil, "exit=127")
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		writeInstallLine(w, nil, err.Error())
		writeInstallLine(w, nil, "exit=127")
		return
	}
	if err := cmd.Start(); err != nil {
		writeInstallLine(w, nil, err.Error())
		writeInstallLine(w, nil, "exit=127")
		return
	}

	var writeMu sync.Mutex
	var wg sync.WaitGroup
	drain := func(r io.Reader) {
		defer wg.Done()
		br := bufio.NewReader(r)
		for {
			chunk, err := br.ReadBytes('\n')
			if len(chunk) > 0 {
				writeInstallLine(w, &writeMu, strings.TrimRight(string(chunk), "\r\n"))
			}
			if err != nil {
				return
			}
		}
	}
	wg.Add(2)
	go drain(stdout)
	go drain(stderr)
	wg.Wait()

	exit := 0
	if err := cmd.Wait(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exit = ee.ExitCode()
		} else {
			exit = 1
		}
	}
	writeInstallLine(w, &writeMu, fmt.Sprintf("exit=%d", exit))
}

func writeInstallLine(w http.ResponseWriter, mu *sync.Mutex, line string) {
	if mu != nil {
		mu.Lock()
		defer mu.Unlock()
	}
	_, _ = fmt.Fprintln(w, line)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
