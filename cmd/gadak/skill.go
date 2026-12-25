package main

// gadak skill install [client] — install the embedded agent skill so agents
// that prefer skills over MCP get schema/query knowledge without a server
// process. Source is go:embed'd (gadak.SkillMarkdown); brew installs work
// without a repo checkout.
//
// The bytes are the same for every host: Codex, Cursor, Gemini, OpenCode, grok
// and the .agents convention all read a SKILL.md directory the way Claude Code
// does, so the only thing a client selects is a path. internal/skillinstall
// owns that table.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	gadak "github.com/midagedev/gadak"
	"github.com/midagedev/gadak/internal/clitool"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/pairing"
	"github.com/midagedev/gadak/internal/skillinstall"
)

// skillClientLines renders the client table for --help. It is generated from
// internal/skillinstall rather than typed out, so a new host cannot be
// installable and undocumented at the same time.
func skillClientLines() string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	for _, c := range skillinstall.Clients() {
		suffix := ""
		if c.Name == skillinstall.DefaultClient {
			suffix = " (default)"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s%s\n", c.Name, c.Label, c.HomeDoc(), suffix)
	}
	_ = tw.Flush()
	return b.String()
}

func printSkillHelp() {
	fmt.Printf(`gadak skill — install the gadak agent skill (schema + query patterns)

Usage:
  gadak skill install [client] [--project] [--dir <path>] [--print] [--force]

Clients — the installed file is byte-identical for all of them; only the
path differs:
%s
Hosts that load an always-on rules file instead of a skill directory
(Copilot, Windsurf, Cline, Kiro, Amp) are not installable this way: use
gadak mcp install <client>, or paste the block from docs/AGENT_SETUP.md.

Options:
  --project   install under the current directory instead of the home
              directory: .claude/skills/gadak/ for claude, .agents/skills/gadak/
              for codex and agents. The other hosts read a rules file rather
              than a project skill directory and refuse --project.
  --dir PATH  install into PATH/gadak/SKILL.md (overrides default and --project)
  --print     print the install plan without writing
  --force     overwrite a SKILL.md gadak did not write (hand-edited or your own)

Upgrades are not conflicts: when the file already there is a copy gadak
installed earlier, it is replaced in place and the command prints "updated:".
Only a file gadak did not write needs --force.

Confirming it loaded: Claude Code lists it under /skills; Codex prints it
inside <skills_instructions> in "codex debug prompt-input".

Examples:
  gadak skill install
  gadak skill install codex
  gadak skill install codex --project
  gadak skill install --print
  gadak skill install --dir /tmp/skills-preview --print
  gadak skill install --force

See also: gadak mcp install, gadak doctor, docs/AGENT_SETUP.md, docs/MCP.md
`, skillClientLines())
}

func cmdSkill(args []string) error {
	if len(args) == 0 || wantsHelp(args) {
		printSkillHelp()
		return nil
	}
	if args[0] == "install" {
		return cmdSkillInstall(args[1:])
	}
	return usageError("skill", "usage: gadak skill install [client] [--project] [--dir <path>] [--print] [--force]")
}

func cmdSkillInstall(args []string) error {
	fs := newFlagSet("skill install")
	project := fs.Bool("project", false, "install under the current directory instead of the home directory")
	dirFlag := fs.String("dir", "", "install into PATH/gadak/SKILL.md (overrides default and --project)")
	printOnly := fs.Bool("print", false, "print the install plan without writing")
	force := fs.Bool("force", false, "overwrite when the existing file differs from the embedded skill")
	if wantsHelp(args) {
		printSkillHelp()
		return nil
	}
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}

	name := skillinstall.DefaultClient
	if len(pos) > 1 {
		return usageError("skill install", "usage: gadak skill install [client] [--project] [--dir <path>] [--print] [--force]")
	}
	if len(pos) == 1 {
		name = strings.ToLower(strings.TrimSpace(pos[0]))
	}
	client, ok := skillinstall.Lookup(name)
	if !ok {
		return skillinstall.UnknownClientError(name)
	}

	dest, err := resolveSkillDestFor(client, *project, *dirFlag)
	if err != nil {
		return err
	}
	if *printOnly {
		// Which host this plan is for, before the paths — with seven clients
		// the destination alone no longer says it.
		fmt.Printf("client:  %s (%s)\n", client.Name, client.Label)
	}
	return installSkill(os.Stdout, gadak.SkillMarkdown(), dest, *force, *printOnly)
}

// resolveSkillDestFor picks the SKILL.md path for one host.
// --dir wins (dir/gadak/SKILL.md); else --project → the host's project skills
// root under the working directory; else the host's user-scope root.
func resolveSkillDestFor(client skillinstall.Client, project bool, dirFlag string) (string, error) {
	if dirFlag != "" {
		return skillinstall.DirDest(dirFlag)
	}
	return client.Dest(skillinstall.OSEnv(), project)
}

// resolveSkillDest is the Claude Code destination — the default client, and
// what auto-install, the daily sync and install-cli all mean when they say
// "the skill".
func resolveSkillDest(project bool, dirFlag string) (string, error) {
	client, ok := skillinstall.Lookup(skillinstall.DefaultClient)
	if !ok {
		return "", fmt.Errorf("internal: no %q client in the skill table", skillinstall.DefaultClient)
	}
	return resolveSkillDestFor(client, project, dirFlag)
}

// installSkill writes content to dest (or plans with printOnly).
//
//	identical  nothing to do (exit 0)
//	stale      a copy gadak wrote, now behind → overwrite, print "updated:"
//	conflict   a file gadak did not write → refuse unless force
//	missing    → install
func installSkill(w io.Writer, content []byte, dest string, force, printOnly bool) error {
	if len(content) == 0 {
		return fmt.Errorf("embedded skill is empty — this binary was built without skills/gadak/SKILL.md")
	}

	// A symlinked dest is judged and written by what it points at (GDK-1520):
	// provider-style layouts link this path to a canonical copy. Renaming a
	// temp file over the link would replace the link itself — the layout
	// breaks and the canonical copy stays stale — so both the classification
	// and the write go to the real file. A dest that does not exist (the
	// common install) stays as typed: EvalSymlinks only resolves what is
	// there.
	if resolved, err := filepath.EvalSymlinks(dest); err == nil {
		dest = resolved
	}

	status, existing, err := skillDestStatus(dest, content)
	if err != nil {
		return err
	}

	if printOnly {
		fmt.Fprintf(w, "source:  embedded skills/gadak/SKILL.md\n")
		fmt.Fprintf(w, "dest:    %s\n", clitool.TildeHome(dest))
		switch status {
		case "missing":
			fmt.Fprintf(w, "status:  missing (would install)\n")
		case "identical":
			fmt.Fprintf(w, "status:  already installed (identical)\n")
		case "stale":
			fmt.Fprintf(w, "status:  stale (gadak installed it; would update)\n")
		case "conflict":
			fmt.Fprintf(w, "status:  differs (use --force to overwrite)\n")
		}
		return nil
	}

	// verb is what the user is told happened. An upgrade of our own copy is an
	// "updated:", so the log of a brew upgrade reads differently from a first
	// install (GDK-92).
	verb := "installed"
	switch status {
	case "identical":
		fmt.Fprintf(w, "already installed: %s\n", clitool.TildeHome(dest))
		fmt.Fprintf(w, "next: restart the agent or open a new session so it picks up the skill\n")
		return nil
	case "stale":
		verb = "updated"
	case "conflict":
		if !force {
			return errSkillConflict(dest, existing)
		}
	case "missing":
		// install below
	default:
		return fmt.Errorf("internal: unknown skill dest status %q", status)
	}

	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", clitool.TildeHome(dir), err)
	}
	// Write via temp + rename so a partial write never leaves a corrupt skill.
	tmp, err := os.CreateTemp(dir, "SKILL.md.*.tmp")
	if err != nil {
		return fmt.Errorf("create temp in %s: %w", clitool.TildeHome(dir), err)
	}
	tmpName := tmp.Name()
	// Best-effort cleanup if we fail before rename.
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write %s: %w", clitool.TildeHome(dest), err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %s: %w", clitool.TildeHome(tmpName), err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp: %w", err)
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return fmt.Errorf("install %s: %w", clitool.TildeHome(dest), err)
	}
	// The receipt is what makes the *next* upgrade a no-question overwrite.
	// Failing to write it costs nothing today, so it never fails the install.
	if err := writeSkillReceipt(dir, content); err != nil {
		fmt.Fprintf(w, "note: could not record the install receipt in %s — the next upgrade may ask for --force\n",
			clitool.TildeHome(dir))
	}

	fmt.Fprintf(w, "%s: %s\n", verb, clitool.TildeHome(dest))
	fmt.Fprintf(w, "next: restart the agent or open a new session so it picks up the skill\n")
	return nil
}

// The provenance classifier, the receipt and the legacy digest table moved to
// internal/skillinstall (GDK-1508) so `gadak doctor`, the installer and the
// desktop app's integrations list can all reach one owner. These aliases keep
// the CLI's own call sites reading the way they did.
var legacySkillDigests = skillinstall.LegacyDigests

func skillDestStatus(dest string, content []byte) (string, []byte, error) {
	return skillinstall.DestStatus(dest, content)
}

func writeSkillReceipt(dir string, content []byte) error {
	return skillinstall.WriteReceipt(dir, content, version)
}

func skillFrontmatterName(content []byte) string { return skillinstall.FrontmatterName(content) }

// skillConflictError is the --force refusal. The message is unchanged from
// the previous errors.New form so `gadak skill install` output stays the same;
// the type lets auto-install detect a conflict without matching the copy.
type skillConflictError struct {
	msg string
}

func (e *skillConflictError) Error() string { return e.msg }

// errSkillConflict refuses a file gadak did not write. When the file carries
// `name: gadak` the message says so, because that is the confusing case: the
// frontmatter says "gadak" but the bytes are not any skill gadak shipped, which
// means someone edited it — and their edit is what --force would destroy.
func errSkillConflict(dest string, existing []byte) error {
	msg := fmt.Sprintf("%s exists and differs from the embedded skill — re-run with --force to overwrite (your edits will be lost)",
		clitool.TildeHome(dest))
	if skillFrontmatterName(existing) == "gadak" {
		msg += "\nit declares `name: gadak` but its contents match no skill gadak shipped, so it is treated as your edit"
	}
	return &skillConflictError{msg: msg}
}

// claudeDirExists reports whether ~/.claude is a directory. That is the
// signal that Claude Code is on this machine; auto-install does not create
// it.
func claudeDirExists() bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	st, err := os.Stat(filepath.Join(home, ".claude"))
	return err == nil && st.IsDir()
}

// ---------------------------------------------------------------------------
// A binary built from a checkout does not write over a real agent home
// (GDK-1531, GDK-1539)
//
// A dev build's embedded SKILL.md is whatever the working tree happens to hold
// — often an uncommitted draft, mid-edit. Measured 2026-09-07, such a draft
// landed in the developer's own ~/.claude/skills/gadak/SKILL.md by two
// different routes: the daily auto-sync (GDK-1531) and autoInstallSkill on
// `gadak init --local` (GDK-1539), which has no rate limit at all and so
// overwrote the copy on every init / pairing / install-cli.
//
// Both routes are *unattended* writes — the user typed `init`, not `skill
// install` — so both ask the same question in the same place rather than each
// carrying its own copy of the rule; a third such path is one call away from
// inheriting it. An explicit `gadak skill install` is the deliberate act and is
// never gated: that is the escape hatch the refusal line names.
//
// The rule a dev build follows is create, never replace. A machine with no
// skill installed loses nothing by getting one; a machine that already has one
// is exactly where a working-tree draft destroys something.
// ---------------------------------------------------------------------------

// skillHomeIsolated is the GADAK_HOME axis of the unattended-write guard, its
// own var so the tests that pin the *sync* behavior (GDK-996) can hold the
// axis off while still isolating their rate-limit stamps under GADAK_HOME —
// the same injection-point pattern as startIssueOpen and searchIsTTY.
var skillHomeIsolated = func() bool { return config.Env("HOME") != "" }

// skillAutoWriteAllowed reports whether an unattended skill write may go ahead
// against what is at dest, printing the single refusal line on w when it may
// not. verb names the write being declined ("syncing" for the daily hook,
// "replacing" for auto-install), so the line reads for the path the user took.
func skillAutoWriteAllowed(w io.Writer, dest, verb string) bool {
	// GADAK_HOME isolates every piece of state this gadak owns into a scratch
	// home — except the skill, whose destination is the real user home either
	// way. An unattended write from a workspace made to be thrown away touches
	// exactly the machine the isolation was meant to leave alone (GDK-1611,
	// measured 2026-09-08: `GADAK_HOME=$(mktemp -d) gadak init --local` printed
	// "skill: updated ~/.claude/skills/gadak/SKILL.md"). The version axis below
	// cannot see this: a release binary is the one allowed to sync. Asked
	// first, so it covers the create case too — the dev-build guard only ever
	// protects a copy that already exists. `gadak skill install` never passes
	// here; it is the deliberate act the refusal line names.
	if skillHomeIsolated() {
		fmt.Fprintf(w, "skill: GADAK_HOME is set — not %s %s (run gadak skill install to do it on purpose)\n",
			verb, clitool.TildeHome(filepath.Dir(dest)))
		return false
	}
	if !skillinstall.IsDevBuild(version) {
		// Two gadaks on one machine — an app and a CLI a release apart — would
		// each put their own skill back whenever they run (GDK-2120). The newer
		// one's stands. Silent: the older one has nothing for a person to do.
		r, ok := skillinstall.ReadReceipt(filepath.Dir(dest))
		return !ok || pairing.VersionSkew(r.GadakVersion, version) != "home-newer"
	}
	// A destination this classifier cannot read — a directory in the way, a
	// permission error — is not a copy the guard is protecting. Let it through
	// so the caller's own error path reports the failure once, in its words.
	status, _, err := skillDestStatus(dest, gadak.SkillMarkdown())
	if err != nil || status == skillinstall.StatusMissing {
		return true
	}
	fmt.Fprintf(w, "skill: dev build — not %s %s (run gadak skill install to do it on purpose)\n",
		verb, clitool.TildeHome(filepath.Dir(dest)))
	return false
}

// ---------------------------------------------------------------------------
// GDK-2070 — creating the skill is consent-gated (GitHub #113)
//
// init (every mode), pairing and install-cli wrote ~/.claude/skills/gadak/
// SKILL.md whenever ~/.claude existed, and nothing asked. Claude Code loads
// every installed skill's description into every session on the machine, so
// the write changes agent behaviour in unrelated projects; a user who set
// gadak up only to read a mirror from scripts removed the file by hand and
// the next init wrote it again — with no flag, config key or environment
// variable to stop it.
//
// The consent point is creating a copy that does not exist. A run that can
// ask (both stdio are terminals, no --json, stdin not already consumed)
// asks once on stderr; empty or y installs, n declines and records the
// machine-wide opt-out, anything else is asked once more and then declines
// without recording. A run that cannot ask installs nothing and says the
// one line that names the deliberate verb. `gadak skill install` never
// passes through here.
// ---------------------------------------------------------------------------

// skillNoSkillFlag is the --no-skill flag's value, set at flag-parse time by
// the commands that accept it (init, install-cli). It rides a package var
// rather than a parameter because the auto-install call sites sit inside
// helpers whose signatures the install-cli tests pin (installCLI); set once
// before any skill decision can run, read only by skillAutoOptedOut.
// Tests that flip it must restore it (t.Cleanup) — it is process state.
var skillNoSkillFlag bool

// stderrIsTerminal reports whether stderr is a character device — the same
// detector as init's stdinIsTerminal and search's stdoutIsTerminal.
func stderrIsTerminal() bool {
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// Terminal seams and the prompt's edges, injectable so the consent branch is
// testable under `go test` where nothing is a TTY (same pattern as
// initIsTerminal / initStdin).
var (
	skillStdinIsTerminal  = stdinIsTerminal
	skillStderrIsTerminal = stderrIsTerminal
	// skillPromptOut is where the question is painted (never w: w carries
	// warnings, and a caller's test may assert its silence while the prompt
	// still happened).
	skillPromptOut io.Writer = os.Stderr
	// skillPromptIn is where the answer is read from.
	skillPromptIn io.Reader = os.Stdin
)

// skillAutoOptedOut is the one opt-out check every automatic skill write
// passes: the --no-skill flag, GADAK_SKILL_AUTO=0 (one process, for CI and
// scripts), or the machine-wide skill.autoInstall=false (which holds across
// workspaces — it lives at the gadak home root, not in a workspace's
// config.json). `gadak skill install` never asks this.
func skillAutoOptedOut() bool {
	if skillNoSkillFlag {
		return true
	}
	if config.Env("SKILL_AUTO") == "0" {
		return true
	}
	return !config.SkillAutoInstallEnabled()
}

// skillAutoOptions is what one run tells the consent gate about itself. The
// terminal half of "can this run ask" is read through the seams above; this
// carries the halves only the caller knows.
type skillAutoOptions struct {
	// jsonOut: stdout is a machine contract (--json) — never prompt, and the
	// JSON document carries "skill":"skipped" instead.
	jsonOut bool
	// stdinUsed: this run already consumed stdin (a token or pairing offer
	// read from "-stdin"), so there is no answer to read.
	stdinUsed bool
}

// interactive reports whether the consent prompt may run.
func (o skillAutoOptions) interactive() bool {
	return !o.jsonOut && !o.stdinUsed && skillStdinIsTerminal() && skillStderrIsTerminal()
}

// askSkillConsent asks once (and, on an answer that is neither yes nor no,
// once more) whether this machine gets the Claude Code skill. dest is the
// SKILL.md path the answer decides. The return is the answer: true installs.
//
// The question goes to skillPromptOut; the result lines (the recorded
// opt-out and how to undo it) go to w, beside the other skill warnings. An
// answer of n records the machine-wide opt-out — that is what makes "a later
// init of a different workspace does not prompt" true — and says the exact
// command that undoes it. A second unreadable answer (garbage twice, or EOF
// before a line arrives) declines without recording: the next interactive
// run asks again rather than silently installing or silently opting out.
func askSkillConsent(w io.Writer, dest string) bool {
	dir := clitool.TildeHome(filepath.Dir(dest))
	rd := bufio.NewReader(skillPromptIn)
	answer := func() (string, bool) {
		fmt.Fprintf(skillPromptOut, "Install the gadak skill for Claude Code into %s? It lets Claude Code sessions on this machine use gadak. [Y/n] ", dir)
		line, err := rd.ReadString('\n')
		if err != nil && line == "" {
			return "", false
		}
		return strings.ToLower(strings.TrimSpace(line)), true
	}
	first, ok := answer()
	if !ok {
		return false
	}
	switch first {
	case "", "y", "yes":
		return true
	case "n", "no":
		if err := config.SetSkillAutoInstall(false); err != nil {
			fmt.Fprintf(w, "skill: not installed — could not record that choice (%v); opt out with `gadak config set skill.autoInstall false`\n", err)
			return false
		}
		fmt.Fprintf(w, "skill: not installed — gadak will not ask again; undo with `gadak config set skill.autoInstall true` (`gadak skill install` still works)\n")
		return false
	}
	// Neither yes nor no: one retry, and whatever it brings is a decline
	// without a recorded opt-out.
	_, _ = answer()
	return false
}

// autoInstallSkill writes the embedded Claude Code skill into the user-level
// dest when ~/.claude already exists. force is always false: a file gadak
// did not write is left in place. The return is one of "installed",
// "skipped", "failed"; it never becomes the caller's exit status.
//
// w receives warnings and the consent-gate lines (the non-install hint, the
// "how to undo" line). Callers pass os.Stderr so --json stdout stays a
// single object.
//
// GDK-2070 order of questions, one owner for every automatic path:
//
//  1. opt-out — --no-skill, GADAK_SKILL_AUTO=0 or the machine-wide
//     skill.autoInstall=false — before anything else: no write, no prompt,
//     no line.
//  2. the unattended-write guard (GDK-1539/GDK-1611), unchanged: GADAK_HOME
//     isolation and the dev-build create-never-replace rule.
//  3. consent, only when the destination is empty: creating a copy that does
//     not exist is the one act that asks. A copy that is already there —
//     identical, stale-but-ours, or someone else's — never prompts (the
//     user consented when it was created, and a foreign file is refused).
func autoInstallSkill(w io.Writer, opts skillAutoOptions) string {
	if w == nil {
		w = io.Discard
	}
	if !claudeDirExists() {
		return "skipped"
	}
	dest, err := resolveSkillDest(false, "")
	if err != nil {
		fmt.Fprintf(w, "warning: skill auto-install: %v\n", err)
		return "failed"
	}
	if skillAutoOptedOut() {
		return "skipped"
	}
	// GDK-1539: a dev build may create the copy but never replace one.
	if !skillAutoWriteAllowed(w, dest, "replacing") {
		return "skipped"
	}
	// The consent gate. A status the classifier cannot read (a directory in
	// the way) is not "missing": fall through so the install attempt below
	// reports the real failure, exactly as before this gate existed.
	if status, _, serr := skillDestStatus(dest, gadak.SkillMarkdown()); serr == nil && status == skillinstall.StatusMissing {
		if !opts.interactive() {
			fmt.Fprintf(w, "skill: not installed — run gadak skill install to let Claude Code use gadak\n")
			return "skipped"
		}
		if !askSkillConsent(w, dest) {
			return "skipped"
		}
	}
	err = installSkill(io.Discard, gadak.SkillMarkdown(), dest, false, false)
	if err == nil {
		return "installed"
	}
	var conflict *skillConflictError
	if errors.As(err, &conflict) {
		fmt.Fprintf(w, "skill: %s exists and differs from the embedded skill — run gadak skill install --force to overwrite\n",
			clitool.TildeHome(dest))
		return "skipped"
	}
	fmt.Fprintf(w, "warning: skill auto-install failed: %v\n", err)
	return "failed"
}

// printSkillAutoResult is the one human line init prints after a successful
// save. JSON callers skip this and put the same token in the document.
//
// GDK-2070: a "skipped" prints nothing here. Every reason a run can skip —
// no ~/.claude, the opt-out, a declined or unaskable prompt, the dev-build
// and GADAK_HOME refusals, a conflict — already said its one line on stderr
// (or is deliberately silent, as --no-skill is), so a second "skill:
// skipped" on stdout would be the doubled refusal this output was cleaned
// of once before (GDK-1545). "installed" is the only status the policy says
// nothing about, so it is the only one this line reports.
func printSkillAutoResult(status string) {
	if status == "installed" {
		dest, err := resolveSkillDest(false, "")
		if err != nil {
			fmt.Printf("skill: installed\n")
			return
		}
		fmt.Printf("skill: installed %s\n", clitool.TildeHome(dest))
		return
	}
}

// ---------------------------------------------------------------------------
// Daily auto-sync: the installed copy follows the binary (GDK-996)
//
// Every layer that receives a tag refreshes itself except the agent contract:
// a skill installed by v0.16 kept teaching v0.16 verbs against a v0.18 binary
// until the user re-ran `gadak skill install`. main() now gives every
// subcommand one refresh chance per day — same move as fzf serving its shell
// integration from the binary (`eval "$(fzf --bash)"`), closing the skew
// between the artifact and the binary that owns it.
//
// The boundaries are the installer's classifier, unchanged and reused:
// `conflict` (a copy gadak did not write — the issue's "foreign") and
// `missing` (no skill installed) are never touched here. Creating a skill
// uninvited is init / `skill install`'s job. A fourth boundary is the binary
// rather than the file: a dev build never syncs (GDK-1531, below).
// ---------------------------------------------------------------------------

// skillAutoSyncStampName is the once-a-day rate-limit stamp, JSON like the
// install receipt. It lives at the gadak home root (config.DirFor("")), not
// under a profile directory: the skill is user-scoped, so the rate limit must
// not reset per workspace.
const skillAutoSyncStampName = "skill-autosync.json"

// skillAutoSyncStamp records when the daily check last ran, so the common
// case — already checked today — costs one small-file read and no skill I/O.
type skillAutoSyncStamp struct {
	LastCheck string `json:"last_check"` // RFC3339, UTC
	// Version is the binary that ran that check. A different binary ignores
	// the date (GDK-2031); a stamp without the field counts as different.
	Version string `json:"version,omitempty"`
}

// skillAutoSyncSkip names the commands the hook never runs for:
//
//	skill        its subcommands own the copy explicitly; the install verb is
//	             the one that must write it
//	mcp          the stdio JSON-RPC server — stdout is protocol and stderr sits
//	             right beside it in the host's log, so no surprise startup lines
//	init         installs the skill itself (autoInstallSkill) and prints its
//	             own one line — a hook line on top of that is the doubled
//	             refusal `gadak init` already fixed once (GDK-1545)
//	install-cli  same: its whole second half is the skill install
var skillAutoSyncSkip = map[string]bool{
	"skill":       true,
	"mcp":         true,
	"init":        true,
	"install-cli": true,
}

func skillAutoSyncStampPath() (string, error) {
	dir, err := config.DirFor("")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, skillAutoSyncStampName), nil
}

// lastSkillAutoCheck returns the stamp's last_check, or "" for a missing,
// unreadable or corrupt stamp — which simply means "check now".
func lastSkillAutoCheck() string {
	return readSkillAutoSyncStamp().LastCheck
}

// readSkillAutoSyncStamp is the zero stamp for a missing, unreadable or
// corrupt file.
func readSkillAutoSyncStamp() skillAutoSyncStamp {
	var s skillAutoSyncStamp
	p, err := skillAutoSyncStampPath()
	if err != nil {
		return s
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return s
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return skillAutoSyncStamp{}
	}
	return s
}

// writeSkillAutoSyncStamp records the check with the running binary's
// version (the package-level `version`).
func writeSkillAutoSyncStamp(path string, now time.Time) {
	raw, err := json.MarshalIndent(skillAutoSyncStamp{LastCheck: now.Format(time.RFC3339), Version: version}, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(path, append(raw, '\n'), 0o600)
}

// skillAutoSyncCheckedToday reports whether stamp (RFC3339) falls on the same
// UTC day as now. An unparsable stamp never rate-limits. A stamp in the
// future (clock set back) also fails the date compare, so the check re-runs
// and rewrites it — the stamp self-heals.
func skillAutoSyncCheckedToday(stamp string, now time.Time) bool {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return false
	}
	y1, m1, d1 := at.UTC().Date()
	y2, m2, d2 := now.UTC().Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

// skillAutoSyncDue is the rate-limit decision: check unless this binary
// already checked today. A different binary version re-checks at once — the
// daily date was written by the previous release, so after an upgrade it
// vouched for a copy that release judged, not this one (GDK-2031). What
// protects repo hooks and dev builds is skillAutoWriteAllowed, not this.
func skillAutoSyncDue(stamp skillAutoSyncStamp, curVersion string, now time.Time) bool {
	if stamp.Version != curVersion {
		return true
	}
	return !skillAutoSyncCheckedToday(stamp.LastCheck, now)
}

// maybeAutoSyncSkill is the once-a-day hook main() puts on the dispatch path.
// It never returns an error and never prints unless it actually updated the
// copy: any failure is swallowed (a read-only gadak home is a supported
// state, applog.Install says so too), so the subcommand's own exit status is
// unaffected either way.
func maybeAutoSyncSkill(w io.Writer, cmd string) {
	if w == nil {
		w = io.Discard
	}
	if skillAutoSyncSkip[cmd] {
		return
	}
	now := time.Now().UTC()
	if !skillAutoSyncDue(readSkillAutoSyncStamp(), version, now) {
		return
	}
	stampPath, err := skillAutoSyncStampPath()
	if err != nil {
		return
	}
	// Mark the day before touching the skill: a write that then fails
	// retries tomorrow, not on every command.
	writeSkillAutoSyncStamp(stampPath, now)

	dest, err := resolveSkillDest(false, "")
	if err != nil {
		return
	}
	content := gadak.SkillMarkdown()
	status, _, err := skillDestStatus(dest, content)
	if err != nil || status != "stale" {
		return
	}
	// GDK-1531: a binary built from a checkout must not push its working-tree
	// SKILL.md into a real agent home. Measured 2026-09-07: a round running
	// `go run ./cmd/gadak …` replaced the developer's installed skill with an
	// uncommitted draft. The rate-limit stamp did not stop it, and could not:
	// the stamp lives under GADAK_HOME while the destination lives under HOME,
	// so any probe that isolates one and not the other hands the hook a fresh
	// day. The version is what actually separates "gadak shipped this" from
	// "someone is editing this right now", so that is what the guard asks.
	//
	// The question is asked here rather than at the top of the function so the
	// refusal costs a day's stamp and appears only when a sync would really
	// have happened — once a day at most, and never for a machine with no
	// skill installed. skillAutoWriteAllowed is the shared owner (GDK-1539);
	// reaching it with status "stale" it always sees a copy in place.
	//
	// GDK-2070: the machine-wide/process opt-out sits beside it and answers
	// first, silently — an opted-out machine refreshes nothing, and the
	// refusal it would print is a question the user already answered.
	if skillAutoOptedOut() || !skillAutoWriteAllowed(w, dest, "syncing") {
		return
	}
	// installSkill reuses the same classifier, the same atomic write and the
	// same receipt, so what lands is byte-identical to `gadak skill install`
	// output and the next classifier still recognises gadak's own copy.
	if err := installSkill(io.Discard, content, dest, false, false); err != nil {
		return
	}
	fmt.Fprintf(w, "skill: updated %s (restart the agent to load it)\n", clitool.TildeHome(dest))
}
