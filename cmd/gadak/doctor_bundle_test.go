package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/applog"
	"github.com/midagedev/gadak/internal/config"
)

// doctorLogHome is a home whose log holds one line of everything a report
// must not carry, and the host a report is useless without.
func doctorLogHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("GADAK_HOME", filepath.Join(home, ".gadak"))
	config.SetProfile("")
	log := applog.Path(filepath.Join(home, ".gadak"))
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	line := "sync failed: GET https://jira.example.com/rest/api/2/issue/LEAKY-42: alice.secret@example.invalid: open " +
		filepath.Join(home, "notes.txt") + ": invalid UTF-8\n"
	for _, p := range []string{log, log + ".1"} {
		if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func assertMasked(t *testing.T, what, s, home string) {
	t.Helper()
	for _, leak := range []string{"LEAKY-42", "alice.secret", home} {
		if strings.Contains(s, leak) {
			t.Errorf("%s carries %q:\n%s", what, leak, s)
		}
	}
	for _, keep := range []string{"jira.example.com", "UTF-8"} {
		if !strings.Contains(s, keep) {
			t.Errorf("%s lost %q:\n%s", what, keep, s)
		}
	}
}

func TestDoctorBundle(t *testing.T) {
	home := doctorLogHome(t)
	out := t.TempDir()
	stdout, stderr, err := captureBoth(t, func() error { return cmdDoctor([]string{"--bundle", out}) })
	if err != nil {
		t.Fatal(err)
	}
	dst := strings.TrimSpace(stdout)
	if filepath.Dir(dst) != out || !strings.HasSuffix(dst, ".tar.gz") {
		t.Fatalf("stdout must be the path and nothing else: %q", stdout)
	}
	if !strings.Contains(stderr, "nothing was sent") {
		t.Errorf("stderr: %q", stderr)
	}

	f, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = string(b)
	}
	if len(got) != 4 {
		t.Fatalf("members: %v", got)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(got["doctor.json"]), &doc); err != nil {
		t.Fatalf("doctor.json does not parse after masking: %v", err)
	}
	for _, name := range []string{"doctor.json", "logs/gadak.log", "logs/gadak.log.1"} {
		assertMasked(t, name, got[name], home)
	}

	// The same path again is refused, and what is there stays.
	if err := cmdDoctor([]string{"--bundle", dst}); err == nil {
		t.Fatal("an existing file was overwritten")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal(err)
	}
}

// doctor's own text says it is safe to paste, and it quotes the log.
func TestDoctorRecentLogIsMasked(t *testing.T) {
	home := doctorLogHome(t)
	assertMasked(t, "doctor text", formatDoctorText(collectDoctor()), home)
}
