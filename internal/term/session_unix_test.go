//go:build !windows

package term

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// The session core, pinned against a real PTY. Every contract doc.go
// states has a test here; a shell is cheap and a mock PTY would only pin
// the mock.

// testManager is New with a grace short enough to observe. The grace is
// the one contract a test cannot wait out honestly (60s), so Config takes
// it — the production default lives in DefaultGrace, checked below.
func testManager(t *testing.T, cfg Config) *Manager {
	t.Helper()
	m := New(cfg)
	t.Cleanup(m.CloseAll)
	return m
}

// shellSession starts /bin/sh, which is the one shell every CI image has.
// $SHELL is what production uses; pinning it here would make the test
// depend on the developer's login shell.
func shellSession(t *testing.T, m *Manager, opts Options) *Session {
	t.Helper()
	if opts.Shell == "" {
		opts.Shell = "/bin/sh"
	}
	s, err := m.Create(opts)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// readUntil collects output until want appears or the deadline passes.
// On Done it drains once before failing: a backlog pending at the end is
// still readable through Take (internal/term), so a marker that arrived in
// the last chunk must not be reported missing.
func readUntil(t *testing.T, a *Attachment, want string, within time.Duration) string {
	t.Helper()
	var got bytes.Buffer
	deadline := time.After(within)
	for {
		select {
		case <-a.Wake():
			got.Write(a.Take())
			if strings.Contains(got.String(), want) {
				return got.String()
			}
		case <-a.Done():
			got.Write(a.Take())
			if strings.Contains(got.String(), want) {
				return got.String()
			}
			t.Fatalf("waiting for %q; attachment ended with %q", want, got.String())
		case <-deadline:
			t.Fatalf("waiting for %q; got %q", want, got.String())
		}
	}
}

// ① The roundtrip: bytes written to the session come back through an
// attachment. Without this nothing else in the package means anything.
func TestSessionEchoRoundtrip(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("echo gadak-roundtrip-ok\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "gadak-roundtrip-ok", 10*time.Second)
}

// Erasing takes a whole character, not its last byte (GDK-2123).
func TestEraseTakesAWholeCharacter(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{Shell: "/bin/sh", Args: []string{"-c", "echo ready; read line; echo \"got<$line>\""}})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "ready", 10*time.Second)
	if _, err := s.Write([]byte("\u314e\x7f\ud558\x7f\ud55c\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "got<\ud55c>", 10*time.Second)
}

// ② Env and cwd are the contract, not the shell's defaults: the pane runs
// an agent, and an agent that starts in the wrong directory with no TERM
// is a different product.
func TestSessionEnvAndDir(t *testing.T) {
	dir := t.TempDir()
	// macOS hands out /var symlinks for TempDir; the shell reports the
	// resolved path, so compare resolved to resolved.
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := testManager(t, Config{WorkDir: dir})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("printf 'D=%s T=%s G=%s S=%s\\n' \"$(pwd -P)\" \"$TERM\" \"$GADAK_TERMINAL\" \"$GADAK_TERMINAL_SESSION\"\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "T=xterm-256color", 10*time.Second)
	if !strings.Contains(out, "D="+real) {
		t.Errorf("cwd: %q does not contain D=%s", out, real)
	}
	if !strings.Contains(out, "G=1") {
		t.Errorf("GADAK_TERMINAL: %q", out)
	}
	// The session's own id, exactly: a `gadak claim` typed in this pane
	// reflects itself into the session this names (GDK-1158).
	if !strings.Contains(out, "S="+s.ID()) {
		t.Errorf("GADAK_TERMINAL_SESSION: %q does not contain S=%s", out, s.ID())
	}
}

// GDK-1158: the issue binding is runtime state on the session — set by the
// serve when a claim lands in that shell, carried by Info for the list
// surface, cleared by an empty key, never persisted anywhere. One session
// holds one issue: a new key replaces the old rather than accumulating.
func TestSessionIssueKeySetGetAndClear(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	if got := s.IssueKey(); got != "" {
		t.Fatalf("fresh session IssueKey = %q; want empty", got)
	}
	if got := s.Info().IssueKey; got != "" {
		t.Fatalf("fresh Info.IssueKey = %q; want empty", got)
	}
	s.SetIssueKey("GDK-1153")
	if got := s.IssueKey(); got != "GDK-1153" {
		t.Fatalf("IssueKey after set = %q", got)
	}
	if got := s.Info().IssueKey; got != "GDK-1153" {
		t.Fatalf("Info.IssueKey after set = %q", got)
	}
	// One session, one issue: a second claim in the same pane replaces.
	s.SetIssueKey("GDK-1164")
	if got := s.IssueKey(); got != "GDK-1164" {
		t.Fatalf("IssueKey after rebind = %q; want the replacement", got)
	}
	// An empty key clears.
	s.SetIssueKey("")
	if got := s.IssueKey(); got != "" {
		t.Fatalf("IssueKey after clear = %q; want empty", got)
	}
	if got := s.Info().IssueKey; got != "" {
		t.Fatalf("Info.IssueKey after clear = %q; want empty", got)
	}
}

// GDK-1195 / GDK-1387: a person's name for a session is runtime state like
// the issue key — set, replaced, cleared, trimmed and capped — and every
// session carries a creation ordinal that is never reused, so the default
// name built from it does not move to another shell when one dies.
func TestSessionNameAndSeq(t *testing.T) {
	m := testManager(t, Config{})
	a := shellSession(t, m, Options{})
	b := shellSession(t, m, Options{})
	if a.Seq() != 1 || b.Seq() != 2 || a.Info().Seq != 1 || b.Info().Seq != 2 {
		t.Fatalf("seq: a=%d b=%d (info %d %d)", a.Seq(), b.Seq(), a.Info().Seq, b.Info().Seq)
	}
	if got := a.Info().Name; got != "" {
		t.Fatalf("fresh Info.Name = %q; want empty", got)
	}
	a.SetName("  fix-tax  ")
	if got := a.Name(); got != "fix-tax" {
		t.Fatalf("Name after set = %q; want trimmed", got)
	}
	if got := a.Info().Name; got != "fix-tax" {
		t.Fatalf("Info.Name after set = %q", got)
	}
	long := strings.Repeat("가", maxNameRunes+10)
	a.SetName(long)
	if got := []rune(a.Name()); len(got) != maxNameRunes {
		t.Fatalf("name not capped: %d runes", len(got))
	}
	a.SetName("")
	if got := a.Name(); got != "" {
		t.Fatalf("Name after clear = %q; want empty", got)
	}
	// Killing the first session does not hand its ordinal to the next one.
	_ = a.Close()
	c := shellSession(t, m, Options{})
	if c.Seq() != 3 {
		t.Fatalf("seq after a kill = %d; want 3 (never reused)", c.Seq())
	}
}

// GDK-1158: two sessions in one manager each carry their own id in their
// shell's environment. The variable names the session a command ran in, so
// it must never degrade into a process-wide value — each pane's claim binds
// to the pane it was typed in, nothing else.
func TestSessionEnvNamesItsOwnSession(t *testing.T) {
	m := testManager(t, Config{})
	s1 := shellSession(t, m, Options{})
	s2 := shellSession(t, m, Options{})
	if s1.ID() == s2.ID() {
		t.Fatal("two sessions share an id")
	}
	a1, err := s1.Attach()
	if err != nil {
		t.Fatal(err)
	}
	a2, err := s2.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.Write([]byte("printf 'ONE=%s\\n' \"$GADAK_TERMINAL_SESSION\"\n")); err != nil {
		t.Fatal(err)
	}
	out1 := readUntil(t, a1, "ONE="+s1.ID(), 10*time.Second)
	if _, err := s2.Write([]byte("printf 'TWO=%s\\n' \"$GADAK_TERMINAL_SESSION\"\n")); err != nil {
		t.Fatal(err)
	}
	out2 := readUntil(t, a2, "TWO="+s2.ID(), 10*time.Second)
	if strings.Contains(out1, s2.ID()) {
		t.Errorf("session 1 saw session 2's id: %q", out1)
	}
	if strings.Contains(out2, s1.ID()) {
		t.Errorf("session 2 saw session 1's id: %q", out2)
	}
}

// GDK-2032: the pane's environment is now built through hostenv.Augment,
// and the ordering contract that must survive that insertion is
// manager.go's Options.Env one — the serve's GADAK_WORKSPACE is appended
// after everything this package sets, so it is always the last duplicate
// and the pane's bare `gadak` answers for the window it lives in. The
// login shell's contribution cannot mask it either: hostenv's whitelist
// never lets GADAK_WORKSPACE cross from a login environment.
func TestSessionCallerEnvStillWinsLast(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{Env: []string{"GADAK_WORKSPACE=wired-2032"}})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("printf 'W=%s\\n' \"$GADAK_WORKSPACE\"\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "W=wired-2032", 10*time.Second)
	if !strings.Contains(out, "W=wired-2032") {
		t.Fatalf("GADAK_WORKSPACE in the pane = %q; want the caller's value", out)
	}
}

// awaitTTYSize keeps asking the child for its own tty size until want shows
// up in the output. One `stty size` plus a fixed wall-clock wait on its echo
// is the shape that flaked under full-suite load (GDK-977/1007/1071): the
// deadline was a bet on scheduling, not on the contract. The question is
// idempotent — Setsize is a synchronous ioctl, so once Resize has returned
// every later probe must answer with the new size — which makes re-asking
// the state-based wait GDK-1007 calls for. The outer deadline only guards a
// size that truly never arrives (a real defect, not load).
func awaitTTYSize(t *testing.T, s *Session, a *Attachment, want string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	var got bytes.Buffer
	for {
		if _, err := s.Write([]byte("stty size\n")); err != nil {
			t.Fatal(err)
		}
		probe := time.After(2 * time.Second)
	drain:
		for {
			select {
			case <-a.Wake():
				got.Write(a.Take())
				if strings.Contains(got.String(), want) {
					return
				}
			case <-a.Done():
				got.Write(a.Take())
				if strings.Contains(got.String(), want) {
					return
				}
				t.Fatalf("waiting for tty size %q; attachment ended with %q", want, got.String())
			case <-probe:
				break drain
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for tty size %q; got %q", want, got.String())
		}
	}
}

// ③ Resize must reach the child, not just the master: the renderer sends
// a size and the program inside has to see it. Asking the child for its
// own tty size is the only proof that matters. Asking it again rather than
// trapping WINCH is deliberate: a WINCH trap in /bin/sh only runs between
// commands, which would test the shell's trap scheduling, not the ioctl.
func TestResizeReachesChild(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{Cols: 80, Rows: 24})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	awaitTTYSize(t, s, a, "24 80", 30*time.Second)
	if err := s.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	awaitTTYSize(t, s, a, "43 132", 30*time.Second)
	if info := s.Info(); info.Cols != 132 || info.Rows != 43 {
		t.Fatalf("Info after resize: %dx%d; want 132x43", info.Cols, info.Rows)
	}
	// Resizes answers "did any client ever correct this PTY's size?", which
	// is what "Cols says 10 and the pane is clearly wider" needs to be
	// diagnosable without a debugger attached to a phone (GDK-1154). It
	// counts applied changes, so a resize to the size already in force is
	// not one.
	if info := s.Info(); info.Resizes != 1 {
		t.Fatalf("Resizes after one change: %d; want 1", info.Resizes)
	}
	if err := s.Resize(132, 43); err != nil {
		t.Fatal(err)
	}
	if info := s.Info(); info.Resizes != 1 {
		t.Fatalf("Resizes after a no-op resize: %d; want 1", info.Resizes)
	}
}

// ④ Close signals the process group, so a grandchild the shell
// backgrounded dies too. Signalling only the shell leaves `sleep &`
// running for its full duration attached to nothing — the orphan class
// this contract exists to close.
func TestCloseKillsProcessGroup(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	// The PTY echoes the command line back, so the marker must not appear
	// in the text typed: printf assembles `kid=<pid>` from pieces.
	if _, err := s.Write([]byte("sleep 300 & printf 'k%s=%s\\n' id $!\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "kid=", 10*time.Second)
	child := grandchildPID(t, out)
	t.Cleanup(func() { killPID(child) })
	if !processAlive(child) {
		t.Fatalf("grandchild %d never started", child)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(child) {
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d still alive after Close", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := m.Get(s.ID()); err == nil {
		t.Fatal("closed session still listed")
	}
}

// TestCloseKillsHUPImmuneGrandchild is the FAIL-first pin for GDK-950.
// A job-control shell puts `sleep &` in a new process group, so
// kill(-shell, SIGKILL) cannot reach it. bash may re-send SIGHUP to its
// jobs on exit, which hides the leak; a grandchild that ignores SIGHUP
// makes the miss deterministic on every platform.
func TestCloseKillsHUPImmuneGrandchild(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("(trap '' HUP; sleep 300) & printf 'k%s=%s\\n' id $!\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "kid=", 10*time.Second)
	child := grandchildPID(t, out)
	t.Cleanup(func() { killPID(child) })
	if !processAlive(child) {
		t.Fatalf("grandchild %d never started", child)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(child) {
		if time.Now().After(deadline) {
			t.Fatalf("HUP-immune grandchild %d still alive after Close", child)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSessionMembers pins the enumerator contract: the shell and a
// background grandchild share a controlling tty, so both appear; a
// zero/-1 device is not a key (that would sweep every daemon).
func TestSessionMembers(t *testing.T) {
	if got := pidsOnTty(0); len(got) != 0 {
		t.Fatalf("pidsOnTty(0) = %v; want empty", got)
	}
	if got := pidsOnTty(-1); len(got) != 0 {
		t.Fatalf("pidsOnTty(-1) = %v; want empty", got)
	}

	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("(trap '' HUP; sleep 300) & printf 'k%s=%s\\n' id $!\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "kid=", 10*time.Second)
	child := grandchildPID(t, out)
	t.Cleanup(func() { killPID(child) })
	if !processAlive(child) {
		t.Fatalf("grandchild %d never started", child)
	}

	members := membersOf(s.PID())
	if !containsPID(members, s.PID()) {
		t.Fatalf("membersOf %v missing shell %d", members, s.PID())
	}
	if !containsPID(members, child) {
		t.Fatalf("membersOf %v missing grandchild %d", members, child)
	}
}

func containsPID(pids []int, want int) bool {
	for _, p := range pids {
		if p == want {
			return true
		}
	}
	return false
}

func killPID(pid int) {
	if pid <= 0 || !processAlive(pid) {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

// grandchildPID reads the `kid=<pid>` line the shell echoed. The PTY
// adds carriage returns and the echo of the command itself, so take the
// last match.
func grandchildPID(t *testing.T, out string) int {
	t.Helper()
	pid := 0
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", "\n"), "\n") {
		_, rest, ok := strings.Cut(strings.TrimSpace(line), "kid=")
		if !ok || rest == "" {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil && n > 0 {
			pid = n
		}
	}
	if pid == 0 {
		t.Fatalf("no child pid in %q", out)
	}
	return pid
}

func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Signal 0 tests for existence. A reparented-but-exited process is
	// reaped by init, so this does not see zombies of our own children.
	return p.Signal(syscall.Signal(0)) == nil
}

// ⑤ Backpressure: a reader that never reads is dropped once its pending
// backlog exceeds AttachBytes, and it never delays a reader that is
// keeping up — the fast reader receives chunk N before chunk N+1 is
// produced, throughout.
//
// GDK-1042 (2026-08-27): the bound this test drives changed from chunk
// count to bytes. The count bound (256 chunks) fired on a client that was
// 256 tiny PTY reads behind — all of 59 KB of `seq` output — which is one
// frame of not being scheduled, not a slow client; a terminal stream is a
// byte stream, so the backlog is measured in bytes and coalesced.
//
// The output is driven through the session's own broadcast rather than
// through a shell flood on purpose: "does not delay beyond the bound" is a
// statement about ordering, and a racing shell can only ever produce
// evidence that it happened to be fast enough this time. The PTY half —
// that the pump is alive after a drop — is asserted at the end through the
// real shell.
func TestSlowAttachmentDroppedWithoutStallingOthers(t *testing.T) {
	// 64 bytes: two of the 32 KiB PTY read chunks' worth of accounting is
	// not the point — the bound is bytes, and one-byte chunks drive it
	// exactly.
	const bound = 64
	m := testManager(t, Config{AttachBytes: bound, RingBytes: 4096})
	// PS1/PS2='' so the interactive shell prints no "$ " prompt. CI measured
	// a prompt arriving late and merging into an emit() ("v$ " for "v",
	// GDK-1070): the shell emits its prompt when it starts waiting for
	// input, which can land after the attaches, so the single Take() below
	// discarded nothing and the prompt surfaced mid-stream. With PS1 empty
	// the whole startup is one meta-mode escape, which readline emits at
	// once on startup and is therefore in the replay each attach is seeded
	// with — not a late arrival.
	s := shellSession(t, m, Options{Env: []string{"PS1=", "PS2="}})
	slow, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	fast, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	// Drain the shell's startup from both attachments until it goes quiet,
	// then start the per-chunk comparisons from an empty queue. How much
	// startup there is depends on the shell — bash emits a readline
	// meta-mode escape, dash emits nothing at all — so a fixed Wake count
	// cannot serve both (CI's /bin/sh is dash: a Wake that never came hung
	// this out). PS1/PS2='' removed the prompt, which was the ONLY output
	// that could arrive late; whatever remains lands at startup, so quiet
	// for a short window means it is all consumed. The Take() keeps slow's
	// never-reads-again identity: it must still be dropped once emit()s
	// exceed its bound below.
	quiesce := func(a *Attachment) {
		for {
			select {
			case <-a.Wake():
				a.Take()
			case <-time.After(300 * time.Millisecond):
				return
			}
		}
	}
	quiesce(slow)
	quiesce(fast)
	for i := 0; i < bound+3; i++ {
		chunk := []byte{byte('a' + i)}
		s.emit(chunk)
		// The fast reader gets this chunk before the next one exists.
		select {
		case <-fast.Wake():
			got := fast.Take()
			if !bytes.Equal(got, chunk) {
				t.Fatalf("chunk %d: fast reader got %q, want %q", i, got, chunk)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("chunk %d: the slow attachment delayed the fast one", i)
		}
		if i < bound {
			select {
			case <-slow.Done():
				t.Fatalf("slow attachment dropped at chunk %d, inside its bound of %d bytes", i, bound)
			default:
			}
		}
	}
	select {
	case <-slow.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("slow attachment was never dropped")
	}
	if end := slow.End(); end.Kind != EndDropped || end.Reason != ReasonSlow {
		t.Fatalf("slow end %+v; want dropped/%s", end, ReasonSlow)
	}
	// Reached, never passed. Not an equality: this runs against a real
	// interactive /bin/sh, and a prompt landing in the same backlog moves
	// where the last chunk that fits stops — the contract is the ceiling,
	// not the exact high-water mark.
	if info := s.Info(); info.BacklogMaxBytes > bound || info.BacklogMaxBytes == 0 {
		t.Fatalf("BacklogMaxBytes %d; want 0 < n <= %d (the bound, reached but never passed)", info.BacklogMaxBytes, bound)
	}
	select {
	case <-fast.Done():
		t.Fatalf("fast attachment ended: %+v", fast.End())
	default:
	}
	if info := s.Info(); info.DroppedAttachments != 1 || info.Attached != 1 {
		t.Fatalf("Info %+v; want 1 dropped, 1 attached", info)
	}
	// The PTY was never the thing dropped: the shell still answers.
	if _, err := s.Write([]byte("echo gadak-after-drop\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, fast, "gadak-after-drop", 10*time.Second)
}

// ⑥ Reattaching inside the grace replays the ring: a phone that loses the
// network for ten seconds comes back to its scrollback, not a blank pane.
func TestReattachReplaysRing(t *testing.T) {
	m := testManager(t, Config{Grace: 5 * time.Second})
	s := shellSession(t, m, Options{})
	first, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("echo gadak-scrollback-mark\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, first, "gadak-scrollback-mark", 10*time.Second)
	first.Detach()
	if end := first.End(); end.Kind != EndDetached {
		t.Fatalf("detached end %+v", end)
	}

	second, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-second.Wake():
		b := second.Take()
		if !strings.Contains(string(b), "gadak-scrollback-mark") {
			t.Fatalf("replay %q missing the mark", b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no ring replay on reattach")
	}
	// And the session is still live after the reattach.
	if _, err := s.Write([]byte("echo gadak-still-live\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, second, "gadak-still-live", 10*time.Second)
}

// A query that a client was there for has its answer, so the replay leaves it
// out (GDK-2121). One printed while nobody was attached still waits for it, and
// the first client that comes is the one that gives it.
func TestReplayAsksOnlyWhatNobodyAnswered(t *testing.T) {
	m := testManager(t, Config{Grace: 20 * time.Second})
	s := shellSession(t, m, Options{Env: []string{"PS1=", "PS2="}})
	const seen, waiting = "\x1b[6n", "\x1b[5n"
	attach := func() *Attachment {
		t.Helper()
		a, err := s.Attach()
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := attach()
	if _, err := s.Write([]byte("printf '\\033[6n'; echo one-$((1)); sleep 1; printf '\\033[5n'; echo two-$((2))\n")); err != nil {
		t.Fatal(err)
	}
	if got := readUntil(t, first, "one-1", 10*time.Second); !strings.Contains(got, seen) {
		t.Fatalf("live output %q has no query", got)
	}
	first.Detach()
	deadline := time.Now().Add(10 * time.Second)
	printed := func() string {
		s.mu.Lock()
		defer s.mu.Unlock()
		return string(s.ring.bytes())
	}
	for !strings.Contains(printed(), "two-2") {
		if time.Now().After(deadline) {
			t.Fatal("the second query never came")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i, want := range []bool{true, false} {
		a := attach()
		got := readUntil(t, a, "two-2", 10*time.Second)
		if strings.Contains(got, seen) {
			t.Errorf("attachment %d is asked again: %q", i+2, got)
		}
		if strings.Contains(got, waiting) != want {
			t.Errorf("attachment %d: the waiting query is there = %v, want %v: %q", i+2, !want, want, got)
		}
		a.Detach()
	}
}

// ⑦ The reconnect grace, both directions: an unattached session is reaped
// when it elapses, and reattaching inside it cancels the reap. Grace is
// injected (Config.Grace) so this costs milliseconds, not a minute — the
// production value is asserted separately below.
func TestGraceReapsOnlyUnattachedSessions(t *testing.T) {
	m := testManager(t, Config{Grace: 120 * time.Millisecond})
	reaped := shellSession(t, m, Options{})
	a, err := reaped.Attach()
	if err != nil {
		t.Fatal(err)
	}
	a.Detach()
	select {
	case <-reaped.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("unattached session was not reaped after the grace")
	}
	if _, err := m.Get(reaped.ID()); err == nil {
		t.Fatal("reaped session still in the manager")
	}

	kept := shellSession(t, m, Options{})
	live, err := kept.Attach()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-kept.Done():
		t.Fatal("a session with a live attachment was reaped")
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := kept.Write([]byte("echo gadak-not-reaped\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, live, "gadak-not-reaped", 10*time.Second)
}

// ⑧ The grace default is the product contract (60s), not whatever a test
// happened to inject.
func TestDefaultsAreTheDocumentedContract(t *testing.T) {
	if DefaultGrace != 60*time.Second {
		t.Errorf("DefaultGrace = %v; doc.go and SECURITY.md say 60s", DefaultGrace)
	}
	if DefaultMaxDetachedLife != 24*time.Hour {
		t.Errorf("DefaultMaxDetachedLife = %v; doc.go says 24h", DefaultMaxDetachedLife)
	}
	if DefaultRingBytes != 256<<10 {
		t.Errorf("DefaultRingBytes = %d; the contract is 256 KiB", DefaultRingBytes)
	}
	if DefaultAttachBytes != 4<<20 {
		t.Errorf("DefaultAttachBytes = %d; doc.go says 4 MiB", DefaultAttachBytes)
	}
	m := New(Config{})
	if m.cfg.Grace != DefaultGrace || m.cfg.RingBytes != DefaultRingBytes || m.cfg.AttachBytes != DefaultAttachBytes || m.cfg.MaxDetachedLife != DefaultMaxDetachedLife {
		t.Fatalf("New(Config{}) did not take the defaults: %+v", m.cfg)
	}
}

// ⑨ Snapshot is the debug surface: the shape a future `gadak terminal
// list` reads, and the fields it must never grow (no output, no token).
func TestSnapshotShape(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{Cols: 100, Rows: 30, TokenID: "deadbeef"})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("echo gadak-snapshot\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "gadak-snapshot", 10*time.Second)

	snap := m.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("Snapshot len %d; want 1", len(snap))
	}
	got := snap[0]
	if got.ID != s.ID() || got.PID <= 0 || got.Cols != 100 || got.Rows != 30 {
		t.Fatalf("Snapshot row %+v", got)
	}
	if got.Attached != 1 || got.BytesOut <= 0 {
		t.Fatalf("Snapshot row %+v; want 1 attached and non-zero bytes_out", got)
	}
	if got.CreatedAt.IsZero() || got.LastOutputAt.IsZero() {
		t.Fatalf("Snapshot row %+v; timestamps unset", got)
	}
	if got.DroppedAttachments != 0 || got.Exited {
		t.Fatalf("Snapshot row %+v", got)
	}
	if !containsPID(got.PIDs, got.PID) {
		t.Fatalf("Snapshot PIDs %v missing shell %d", got.PIDs, got.PID)
	}
	// Session ids are random, not sequential: a second session must not
	// be guessable from the first.
	s2 := shellSession(t, m, Options{})
	if len(s2.ID()) != 32 || s2.ID() == s.ID() {
		t.Fatalf("ids %q and %q are not 128-bit random hex", s.ID(), s2.ID())
	}
}

// GDK-988: Info is the create path's answer and must stay a pure field
// copy. Filling PIDs there made every terminal create walk the whole
// process table (kern.proc.all on darwin); the list path owns the walk.
// FAIL-first on the pre-GDK-988 code: Info().PIDs was non-nil for any
// live shell.
func TestInfoDoesNotWalkTheProcessTable(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	if _, err := s.Attach(); err != nil {
		t.Fatal(err)
	}
	if got := s.Info().PIDs; got != nil {
		t.Fatalf("Info().PIDs = %v; want nil — only Snapshot fills PIDs (GDK-988)", got)
	}
	snap := m.Snapshot()
	if len(snap) != 1 {
		t.Fatalf("Snapshot len %d; want 1", len(snap))
	}
	if !containsPID(snap[0].PIDs, s.PID()) {
		t.Fatalf("Snapshot PIDs %v missing shell %d", snap[0].PIDs, s.PID())
	}
}

// ⑩ CloseByToken is the revoke path: only sessions opened with that token
// die, and their clients are told why. A loopback session (empty token id)
// is never matched — revoking a phone's token must not kill the local
// pane.
func TestCloseByTokenCutsOnlyThatToken(t *testing.T) {
	m := testManager(t, Config{})
	paired := shellSession(t, m, Options{TokenID: "tok-a"})
	other := shellSession(t, m, Options{TokenID: "tok-b"})
	local := shellSession(t, m, Options{})
	a, err := paired.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if ids := m.TokenIDs(); len(ids) != 2 || ids[0] != "tok-a" || ids[1] != "tok-b" {
		t.Fatalf("TokenIDs %v; want [tok-a tok-b]", ids)
	}
	if n := m.CloseByToken("tok-a"); n != 1 {
		t.Fatalf("CloseByToken closed %d; want 1", n)
	}
	select {
	case <-a.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("attachment not ended by CloseByToken")
	}
	if end := a.End(); end.Kind != EndClosed || end.Reason != ReasonRevoked {
		t.Fatalf("end %+v; want closed/%s", end, ReasonRevoked)
	}
	if _, err := m.Get(paired.ID()); err == nil {
		t.Fatal("revoked session still live")
	}
	if _, err := m.Get(other.ID()); err != nil {
		t.Fatal("a different token's session was cut")
	}
	if _, err := m.Get(local.ID()); err != nil {
		t.Fatal("a loopback session was cut by a token revoke")
	}
	if n := m.CloseByToken(""); n != 0 {
		t.Fatalf("CloseByToken(\"\") closed %d sessions; must match nothing", n)
	}
}

// ⑪ A shell that exits on its own ends its attachments with its status,
// and leaves the manager.
func TestShellExitEndsAttachments(t *testing.T) {
	m := testManager(t, Config{})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("exit 7\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-a.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("attachment did not end when the shell exited")
	}
	if end := a.End(); end.Kind != EndExited || end.Code != 7 {
		t.Fatalf("end %+v; want exited/7", end)
	}
	if _, err := s.Write([]byte("x\n")); err == nil {
		t.Fatal("write to an exited session succeeded")
	}
	if _, err := m.Get(s.ID()); err == nil {
		t.Fatal("exited session still in the manager")
	}
}

// ⑫ CloseAll is server shutdown: no shell outlives the serve.
func TestCloseAllReapsEverything(t *testing.T) {
	m := New(Config{})
	a := shellSession(t, m, Options{})
	b := shellSession(t, m, Options{})
	m.CloseAll()
	for _, s := range []*Session{a, b} {
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("session %s survived CloseAll", s.ID())
		}
	}
	if n := len(m.Snapshot()); n != 0 {
		t.Fatalf("Snapshot after CloseAll: %d rows", n)
	}
	if _, err := m.Create(Options{Shell: "/bin/sh"}); err == nil {
		t.Fatal("Create succeeded after CloseAll")
	}
}

// ⑬ The ring is bounded and replays the tail, not the head: a session that
// printed a megabyte replays the last 256 KiB worth, in order.
func TestRingKeepsTheTail(t *testing.T) {
	r := newRing(8)
	r.write([]byte("abc"))
	if string(r.bytes()) != "abc" {
		t.Fatalf("ring %q", r.bytes())
	}
	r.write([]byte("defghij"))
	if got := string(r.bytes()); got != "cdefghij" {
		t.Fatalf("ring %q; want cdefghij", got)
	}
	r.write([]byte("0123456789"))
	if got := string(r.bytes()); got != "23456789" {
		t.Fatalf("ring %q; want 23456789", got)
	}
	if len(r.buf) != 8 {
		t.Fatalf("ring buffer grew to %d", len(r.buf))
	}
}

// ⑭ A shell that cannot be started is an error, not a half-built session
// the manager then holds forever.
func TestCreateFailureLeavesNoSession(t *testing.T) {
	m := testManager(t, Config{})
	if _, err := m.Create(Options{Shell: filepath.Join(t.TempDir(), "no-such-shell")}); err == nil {
		t.Fatal("Create with a missing shell succeeded")
	}
	if n := len(m.Snapshot()); n != 0 {
		t.Fatalf("Snapshot after a failed Create: %d rows", n)
	}
}

func TestMain(m *testing.M) {
	// `stty` is what TestResizeReachesChild proves the child saw. Skipping
	// silently would leave the resize contract unpinned, so say it.
	if _, err := exec.LookPath("stty"); err != nil {
		os.Stderr.WriteString("term tests: stty not found; the resize contract cannot be pinned here\n")
	}
	os.Exit(m.Run())
}

// TestMemberWalkHappensOnceAndCannotCatchALaterSession pins the invariant
// the first GDK-950 fix got wrong: the controlling-terminal walk must
// happen once, while the shell is alive and owns the device, and never
// again.
//
// Repeating it at the SIGKILL stage looks harmless and is not. The kernel
// revokes the terminal when the session leader exits and hands the device
// number to the next PTY, so the second walk returns either nothing or
// another session's shell — which then gets SIGKILLed. Measured on Linux,
// where every /dev/pts slot reported tty_nr 0x8800: closing shell 19
// re-walked and found shell 20, a session opened moments later.
//
// The sequence below is that race made deterministic: capture, release the
// device, let another session take it, signal again. Signal 0 is used
// because only the target set is under test, not the delivery. On a
// platform that does not reuse the device the assertion is simply always
// true; the pin is meaningful where the reuse is real.
func TestMemberWalkHappensOnceAndCannotCatchALaterSession(t *testing.T) {
	m := testManager(t, Config{})
	first := shellSession(t, m, Options{})
	firstProc := first.proc

	// Capture while the shell is alive: this is the only trustworthy walk.
	if err := firstProc.signalSession(syscall.Signal(0)); err != nil {
		t.Fatal(err)
	}
	firstProc.seenMu.Lock()
	captured := len(firstProc.seen)
	firstProc.seenMu.Unlock()
	if captured == 0 {
		t.Skip("no controlling-terminal members visible on this platform")
	}

	// Release the device so the next PTY can be handed the same number.
	_ = first.Close()

	second := shellSession(t, m, Options{})
	secondPID := second.PID()
	if secondPID <= 0 {
		t.Fatal("second session has no pid")
	}

	// A second walk here is what the regression did. It must not happen.
	if err := firstProc.signalSession(syscall.Signal(0)); err != nil {
		t.Fatal(err)
	}
	firstProc.seenMu.Lock()
	_, caught := firstProc.seen[secondPID]
	members := make([]int, 0, len(firstProc.seen))
	for pid := range firstProc.seen {
		members = append(members, pid)
	}
	firstProc.seenMu.Unlock()
	if caught {
		t.Fatalf("the closed session's member set %v picked up shell %d of a later session", members, secondPID)
	}
}

// ⑫ Work outlives the tab. A detached session whose shell still holds a
// process — an agent, a build, an editor — is not idle, and the reconnect
// grace must not reap it. Nothing else on the machine knows that work is
// there: the shell is its only parent (GDK-994).
func TestGraceSparesADetachedSessionThatIsStillWorking(t *testing.T) {
	m := testManager(t, Config{Grace: 150 * time.Millisecond})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	// A long job, started the way a user starts one and left running.
	if _, err := s.Write([]byte("sleep 300 & printf 'k%s=%s\\n' id $!\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "kid=", 10*time.Second)
	child := grandchildPID(t, out)
	t.Cleanup(func() { killPID(child) })

	a.Detach() // the tab closes, the laptop sleeps, the phone backgrounds

	select {
	case <-s.Done():
		t.Fatal("a detached session with a live child was reaped: the work is gone")
	case <-time.After(1 * time.Second):
	}
	if !processAlive(child) {
		t.Fatalf("child %d was killed with the session", child)
	}
	// And it can be picked up again, with its scrollback.
	back, err := s.Attach()
	if err != nil {
		t.Fatalf("reattach after the grace: %v", err)
	}
	if _, err := s.Write([]byte("echo gadak-work-survived\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, back, "gadak-work-survived", 10*time.Second)
}

// ⑬ The ceiling on ⑫. Work keeps re-arming the grace, but not forever:
// past MaxDetachedLife an unattended session is closed however busy it
// looks, so one stray `sleep infinity` cannot hold a shell for the life
// of the serve.
func TestDetachedLifeIsCapped(t *testing.T) {
	m := testManager(t, Config{Grace: 60 * time.Millisecond, MaxDetachedLife: 400 * time.Millisecond})
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("sleep 300 & printf 'k%s=%s\\n' id $!\n")); err != nil {
		t.Fatal(err)
	}
	out := readUntil(t, a, "kid=", 10*time.Second)
	child := grandchildPID(t, out)
	t.Cleanup(func() { killPID(child) })

	a.Detach()
	select {
	case <-s.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a busy session outlived MaxDetachedLife")
	}
	// It got there by sparing first, not by ignoring the work.
	if got := s.Info().GraceExtensions; got == 0 {
		t.Fatal("the session was reaped at the first grace; the cap, not the work check, should have ended it")
	}
}

// ⑭ The second signal on its own. A shell that is still talking is not
// idle either, even with nothing but itself on the terminal — the member
// walk is one of two answers, not the only one.
func TestOutputDuringTheGraceSparesTheSession(t *testing.T) {
	m := testManager(t, Config{Grace: time.Hour}) // the timer must not fire; we call reap's owner directly
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	a.Detach()
	if got := s.idleForReap(); got != reapClose {
		t.Fatalf("a quiet detached shell: idleForReap = %v; want reapClose", got)
	}
	s.emit([]byte("still here\n"))
	if got := s.idleForReap(); got != reapSpare {
		t.Fatalf("output arrived inside the grace: idleForReap = %v; want reapSpare", got)
	}
	// And an attachment beats both signals.
	if _, err := s.Attach(); err != nil {
		t.Fatal(err)
	}
	if got := s.idleForReap(); got != reapGone {
		t.Fatalf("reattached: idleForReap = %v; want reapGone", got)
	}
}

// ⑮ The window ⑫ opened, closed. reap now walks the process table with
// the lock released, so an Attach can land between "not idle" and the
// kill. The claim is the arbiter: with something attached it refuses, and
// once it succeeds the session takes no new attachments — a client either
// wins outright or is told the session is closed, never handed a pane
// that dies under it.
func TestReapClaimAndAttachCannotBothWin(t *testing.T) {
	m := testManager(t, Config{Grace: time.Hour}) // the timer must not fire
	s := shellSession(t, m, Options{})
	a, err := s.Attach()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.claimClose(ReasonReaped, true); got != closeSkip {
		t.Fatalf("claim with a live attachment = %v; want closeSkip", got)
	}
	a.Detach()
	if got := s.claimClose(ReasonReaped, true); got != closeOwned {
		t.Fatalf("claim on an idle session = %v; want closeOwned", got)
	}
	if _, err := s.Attach(); !errors.Is(err, ErrSessionClosed) {
		t.Fatalf("Attach on a claimed session: err = %v; want ErrSessionClosed", err)
	}
	s.terminate()
	<-s.Done()
}

// GDK-914: once the PTY master is closed, a Write or resize must report the
// session-closed contract, not the raw fd error underneath it. This is the
// race terminate() opens at session.go — it closes the master to unblock the
// pump while finished is still false, so Session.Write's finished precheck
// does not catch it and the bare os.File error would otherwise leak out. The
// ptyProc owns the fd, so it owns the mapping; testing it here needs no pump
// and no finish, which is what makes the assertion deterministic.
func TestPTYWriteResizeAfterCloseIsSessionClosed(t *testing.T) {
	p, err := startProc(Options{Shell: "/bin/sh", Args: []string{"-c", "sleep 300"}})
	if err != nil {
		t.Fatalf("startProc: %v", err)
	}
	t.Cleanup(func() {
		if p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		_, _ = p.wait()
	})
	if err := p.closePTY(); err != nil {
		t.Fatalf("closePTY: %v", err)
	}
	if _, err := p.Write([]byte("x")); !errors.Is(err, ErrSessionClosed) {
		t.Errorf("Write after close = %v; want ErrSessionClosed", err)
	}
	if err := p.resize(80, 24); !errors.Is(err, ErrSessionClosed) {
		t.Errorf("resize after close = %v; want ErrSessionClosed", err)
	}
	// A genuine still-open write is untouched by the mapping: closePTY is
	// idempotent (closeOnce) and closed stays latched, but that is the only
	// state that maps — an open proc returns its own errors verbatim.
}

// GDK-1102, the fourth recurrence of the resize flake: attempt-1 CI logs
// showed the child answering every 2s probe with the OLD size for a full
// 30s — the resize itself was lost, not late. TIOCSWINSZ goes through
// creack/pty's raw syscall.Syscall, which the runtime does not retry, so a
// SIGURG preemption landing mid-ioctl surfaces as EINTR — and the stream
// handlers discard Resize errors by contract ("a bad size is the client's
// bug"). The owner of the ioctl must therefore absorb EINTR itself.
func TestResizeRetriesEINTR(t *testing.T) {
	orig := ptySetsize
	t.Cleanup(func() { ptySetsize = orig })
	calls := 0
	var got pty.Winsize
	ptySetsize = func(_ *os.File, ws *pty.Winsize) error {
		calls++
		if calls <= 2 {
			return syscall.EINTR
		}
		got = *ws
		return nil
	}
	p := &ptyProc{}
	if err := p.resize(132, 43); err != nil {
		t.Fatalf("resize with transient EINTR = %v; want nil after retry", err)
	}
	if calls != 3 {
		t.Errorf("Setsize called %d times; want 3 (two EINTR retries)", calls)
	}
	if got.Cols != 132 || got.Rows != 43 {
		t.Errorf("final Setsize got %dx%d; want 132x43", got.Cols, got.Rows)
	}
}

// GDK-1192: the set can return nil and not take (CI run 33736397672 read
// 80x24 back from the master after a nil TIOCSWINSZ 132x43). The owner
// re-issues until the kernel reads the size back, and a size that never
// holds is an error — not a silent no-op the child answers old probes from.
func TestResizeReissuesUntilTheKernelReadsItBack(t *testing.T) {
	origSet, origGet := ptySetsize, ptyGetsize
	t.Cleanup(func() { ptySetsize, ptyGetsize = origSet, origGet })
	sets := 0
	ptySetsize = func(_ *os.File, _ *pty.Winsize) error { sets++; return nil }
	reads := 0
	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) {
		reads++
		if reads < 3 {
			return &pty.Winsize{Cols: 80, Rows: 24}, nil // the set did not take, twice
		}
		return &pty.Winsize{Cols: 132, Rows: 43}, nil
	}
	p := &ptyProc{}
	if err := p.resize(132, 43); err != nil {
		t.Fatalf("resize = %v; want nil once the read-back matches", err)
	}
	if sets != 3 {
		t.Errorf("Setsize called %d times; want 3 (re-issued after two stale read-backs)", sets)
	}
	// GDK-1192: each exit records the branch it took, so the next CI failure
	// log can name it instead of guessing between the two silent successes.
	if e := p.lastResizeExit(); e != "matched/3" {
		t.Errorf("lastResizeExit = %q; want matched/3 after the third read-back agrees", e)
	}

	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) { return &pty.Winsize{Cols: 80, Rows: 24}, nil }
	sets = 0
	err := p.resize(132, 43)
	if err == nil || !strings.Contains(err.Error(), "still reads 80x24") {
		t.Fatalf("a size that never holds must surface, got %v", err)
	}
	if sets != resizeReadBackAttempts {
		t.Errorf("Setsize called %d times; want %d bounded attempts", sets, resizeReadBackAttempts)
	}
	if e := p.lastResizeExit(); e != "exhausted" {
		t.Errorf("lastResizeExit = %q; want exhausted after the bounded attempts", e)
	}

	// A read-back that cannot be taken is not evidence: the set is trusted.
	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) { return nil, syscall.EBADF }
	if err := p.resize(132, 43); err != nil {
		t.Fatalf("unverifiable read-back must trust the set, got %v", err)
	}
	if e := p.lastResizeExit(); !strings.HasPrefix(e, "unverified:") {
		t.Errorf("lastResizeExit = %q; want it to start with unverified:", e)
	}

	// First-attempt agreement names its attempt count.
	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) { return &pty.Winsize{Cols: 132, Rows: 43}, nil }
	if err := p.resize(132, 43); err != nil {
		t.Fatalf("immediate agreement = %v; want nil", err)
	}
	if e := p.lastResizeExit(); e != "matched/1" {
		t.Errorf("lastResizeExit = %q; want matched/1", e)
	}
}

// GDK-1192: the read-back is not durable. Two macOS CI runs (34969829676,
// 35091105299) recorded `LastResizeExit:matched/1` — set returned nil, the
// master read the new size back at once — and then the same master read the
// session's creation size, with nothing in this package having written one in
// between. The child's first answer after the resize was already the old size
// in both, so the revert lands inside two seconds of a verified set.
//
// So the owner holds the size after verifying it, and says so. The seams make
// the kernel misbehave on cue in the one way the runners did: agree at set
// time, disagree afterwards.
//
// FAIL-first (2026-09-18, with the holdSize call removed from resize):
//
//	the size was never put back: kernel reads 80x24 after 1 Setsize calls
func TestResizeHoldsTheSizeAfterTheKernelTakesItBack(t *testing.T) {
	origSet, origGet, origHold := ptySetsize, ptyGetsize, resizeHoldSchedule
	t.Cleanup(func() { ptySetsize, ptyGetsize, resizeHoldSchedule = origSet, origGet, origHold })
	// Short and few: this test is about the loop, not about the wall clock.
	resizeHoldSchedule = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond, 5 * time.Millisecond}

	var mu sync.Mutex
	sets := 0
	live := pty.Winsize{Cols: 80, Rows: 24}
	reverted := false
	ptySetsize = func(_ *os.File, ws *pty.Winsize) error {
		mu.Lock()
		defer mu.Unlock()
		sets++
		live = *ws
		return nil
	}
	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) {
		mu.Lock()
		defer mu.Unlock()
		if !reverted && sets > 0 && live.Cols == 132 {
			// The first read is the verification, and it agrees. The kernel
			// takes it back immediately after.
			reverted = true
			got := live
			live = pty.Winsize{Cols: 80, Rows: 24}
			return &got, nil
		}
		got := live
		return &got, nil
	}

	// A file, because a proc with no master has nothing to hold. Anything
	// the seams ignore will do.
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	p := &ptyProc{f: f}
	t.Cleanup(func() { p.closed.Store(true) })

	if err := p.resize(132, 43); err != nil {
		t.Fatalf("resize = %v; want nil (the read-back agreed)", err)
	}
	if e := p.lastResizeExit(); e != "matched/1" {
		t.Fatalf("lastResizeExit right after the set = %q; want matched/1", e)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		cols, rows, n := live.Cols, live.Rows, sets
		mu.Unlock()
		// The exit string is part of the condition, not a later assertion:
		// holdLoop records it after the set returns, so a wait that stops at
		// the size alone can read the string one instant too early.
		if cols == 132 && rows == 43 && n == 2 && strings.HasPrefix(p.lastResizeExit(), "reverted@") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the size was never put back: kernel reads %dx%d after %d Setsize calls, exit %q", cols, rows, n, p.lastResizeExit())
		}
		time.Sleep(2 * time.Millisecond)
	}
	if e := p.lastResizeExit(); !strings.Contains(e, "→reapplied") {
		t.Errorf("lastResizeExit = %q; want it to name the revert and the re-apply", e)
	}
	if !strings.HasPrefix(p.lastResizeExit(), "reverted@") {
		t.Errorf("lastResizeExit = %q; want it to start with reverted@", p.lastResizeExit())
	}
}

// A newer resize replaces what the hold loop is defending, and does not
// start a second loop that would fight it.
func TestResizeHoldDefendsTheLatestSizeOnly(t *testing.T) {
	origSet, origGet, origHold := ptySetsize, ptyGetsize, resizeHoldSchedule
	t.Cleanup(func() { ptySetsize, ptyGetsize, resizeHoldSchedule = origSet, origGet, origHold })
	resizeHoldSchedule = []time.Duration{20 * time.Millisecond, 20 * time.Millisecond, 20 * time.Millisecond}

	var mu sync.Mutex
	live := pty.Winsize{Cols: 80, Rows: 24}
	ptySetsize = func(_ *os.File, ws *pty.Winsize) error {
		mu.Lock()
		defer mu.Unlock()
		live = *ws
		return nil
	}
	ptyGetsize = func(_ *os.File) (*pty.Winsize, error) {
		mu.Lock()
		defer mu.Unlock()
		got := live
		return &got, nil
	}
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	p := &ptyProc{f: f}
	t.Cleanup(func() { p.closed.Store(true) })

	if err := p.resize(132, 43); err != nil {
		t.Fatal(err)
	}
	if err := p.resize(100, 30); err != nil {
		t.Fatal(err)
	}
	time.Sleep(120 * time.Millisecond)
	mu.Lock()
	cols, rows := live.Cols, live.Rows
	mu.Unlock()
	if cols != 100 || rows != 30 {
		t.Errorf("kernel reads %dx%d; want 100x30 — the hold must defend the latest size, not an earlier one", cols, rows)
	}
}

// A non-EINTR failure still surfaces (and still maps to ErrSessionClosed
// once the PTY is gone — the closed-flag contract above is untouched).
func TestResizeNonEINTRErrorSurfaces(t *testing.T) {
	orig := ptySetsize
	t.Cleanup(func() { ptySetsize = orig })
	ptySetsize = func(_ *os.File, _ *pty.Winsize) error { return syscall.EIO }
	p := &ptyProc{}
	if err := p.resize(80, 24); !errors.Is(err, syscall.EIO) {
		t.Errorf("resize = %v; want EIO to surface", err)
	}
}
