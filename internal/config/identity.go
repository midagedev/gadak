package config

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
)

const (
	// Name is the CLI binary, desktop app, and user-facing product name.
	Name = "gadak"
	// DirName is the directory under $HOME that holds the default profile.
	DirName = ".gadak"
	// DevDirName is the home a dev build uses instead of DirName when
	// GADAK_HOME is unset (GDK-1697): a checkout build and the installed
	// release never share workspace files by accident. SetDevBuild flips it.
	DevDirName = ".gadak-dev"
	// DBFile is the SQLite filename inside a profile directory.
	DBFile = "gadak.db"
	// EnvPrefix is prepended to HOME, PROFILE, WORKSPACE, TOKEN, SITE, EMAIL, PROJECTS.
	EnvPrefix = "GADAK_"
)

// envSuffixes is every suffix production currently passes to Env. Env itself
// does not consult this map — a new call site works immediately. The map is
// only the runtime allowlist for warnUnknownGADAK. A hardcoded census is
// unavoidable here: Env is a generic constructor, the suffixes live at call
// sites across packages, and the process cannot scan its own source. It is
// not left to rot: tools/doc-checks.sh check 18 derives the same set from
// the Go source and fails when this map falls behind.
var envSuffixes = map[string]struct{}{
	"HOME": {}, "PROFILE": {}, "WORKSPACE": {}, "TOKEN": {}, "SITE": {}, "EMAIL": {}, "PROJECTS": {},
	// SKILL_AUTO=0 is the one-process skill auto-install opt-out (GDK-2070),
	// read by cmd/gadak's consent gate beside the machine-wide setting.
	"SKILL_AUTO": {},
}

// envLiterals are GADAK_* names production reads via os.Getenv, not Env.
// cmd/gadak/views.go (GADAK_NO_OPEN), desktop/integrations.go
// (GADAK_DESKTOP_CLI), internal/config/actor.go (GADAK_ACTOR, GDK-586),
// cmd/gadak/agent_write.go's claim reflection (GADAK_TERMINAL_SESSION,
// GDK-1158 — published by internal/term into every pane shell, so without
// this entry warnUnknownGADAK would call every pane's own claim a ghost),
// cmd/gadak/workspace_cmd.go's pane check (GADAK_TERMINAL, the flag
// internal/term sets beside it — GDK-1362 silences the env-workspace
// warning inside a pane), and internal/store/store.go's dev-build
// migration override (GADAK_DEV_MIGRATE, dev-lockout — the way out of
// SchemaForwardRefusedError; read at the open boundary so every caller of
// OpenWith inherits it). Check 18 covers these too.
var envLiterals = map[string]struct{}{
	"GADAK_NO_OPEN":          {},
	"GADAK_DESKTOP_CLI":      {},
	"GADAK_ACTOR":            {},
	"GADAK_TERMINAL":         {},
	"GADAK_TERMINAL_SESSION": {},
	"GADAK_DEV_MIGRATE":      {},
	// GADAK_CLOCK pins the serve's request-path clock at one frozen instant
	// — fixture clock for demos and e2e (GDK-1975), read where the server
	// is constructed (internal/server serverClock).
	"GADAK_CLOCK": {},
	// GADAK_HTTP_TIMEOUT is the origin clients' per-request timeout
	// (internal/httppolicy DefaultTimeout).
	"GADAK_HTTP_TIMEOUT": {},
}

// envHarness are names this repository's own harness exports into the
// environment a gadak process then runs in — `make media` sets GADAK_MEDIA
// before Playwright starts e2e/serve.sh, which runs `gadak status`. The
// binary does not read them, but warning about them would be pure noise in
// the project's own workflows, so they are silent. This map is the one
// place staleness is harmless: a missing name costs a spurious line, never
// a ghost that stays quiet, so check 18 deliberately does not police it.
var envHarness = map[string]struct{}{
	"GADAK_MEDIA":     {},
	"GADAK_PERF":      {},
	"GADAK_FRESHEN":   {},
	"GADAK_BASE_PATH": {},
}

// envPublished are names gadak *sets* for a process it starts, rather than
// names it reads. GADAK_TERMINAL marks the shell behind the terminal pane
// (internal/term/session_unix.go), the way a terminal emulator sets
// TERM_PROGRAM — a prompt or an rc file is meant to see it.
//
// They belong here because the warning is about ghosts: a GADAK_* name that
// looks like it configures something and does not. A marker this binary
// published itself is the opposite of a ghost, and warning about it means
// every `gadak` command run inside gadak's own terminal opens with a line
// telling the user that gadak does not recognise gadak (found on camera
// while recording the 0.18 terminal clip, GDK-961).
var envPublished = map[string]struct{}{
	"GADAK_TERMINAL": {},
}

// Env returns GADAK_<suffix>. An empty value is treated as unset, the same
// rule warnUnknownGADAK follows, so a blank export cannot masquerade as a
// setting.
func Env(suffix string) string {
	return os.Getenv(EnvPrefix + suffix)
}

var unknownEnvWarnOnce sync.Once

func knownGADAK(name string) bool {
	if !strings.HasPrefix(name, EnvPrefix) {
		return true
	}
	suffix := strings.TrimPrefix(name, EnvPrefix)
	if _, ok := envSuffixes[suffix]; ok {
		return true
	}
	if _, ok := envLiterals[name]; ok {
		return true
	}
	if _, ok := envPublished[name]; ok {
		return true
	}
	_, ok := envHarness[name]
	return ok
}

// warnUnknownGADAK prints one stderr line when a GADAK_* variable is set
// that this process does not read. Empty values are unset (same as Env).
// Called from DBPath — that is the moment a ghost like GADAK_DB would have
// been believed to relocate the mirror. stdout is untouched (gadak sql
// contract).
func warnUnknownGADAK() {
	unknownEnvWarnOnce.Do(func() {
		var unknown []string
		for _, kv := range os.Environ() {
			name, val, ok := strings.Cut(kv, "=")
			if !ok || val == "" {
				continue
			}
			if !strings.HasPrefix(name, EnvPrefix) {
				continue
			}
			if knownGADAK(name) {
				continue
			}
			unknown = append(unknown, name)
		}
		if len(unknown) == 0 {
			return
		}
		sort.Strings(unknown)
		fmt.Fprintf(os.Stderr, "gadak: ignoring unrecognised %s (not read; home is GADAK_HOME, workspace is GADAK_WORKSPACE; GADAK_PROFILE still works)\n", strings.Join(unknown, ", "))
	})
}
