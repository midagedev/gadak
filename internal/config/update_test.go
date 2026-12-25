package config

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Several processes each change their own fields of one config.json. All of the
// changes must be in it at the end.
func TestUpdateFromSeveralProcessesLosesNothing(t *testing.T) {
	const procs, writes = 4, 10
	if id := os.Getenv("CONFIG_TEST_WRITER"); id != "" {
		c, err := LoadFor("")
		if err != nil {
			t.Fatal(err)
		}
		for i := range writes {
			if err := c.Update(func(c *Config) error {
				if c.GroupLabels == nil {
					c.GroupLabels = map[string]string{}
				}
				c.GroupLabels[fmt.Sprintf("%s-%d", id, i)] = "x"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	var cmds []*exec.Cmd
	for i := range procs {
		c := exec.Command(os.Args[0], "-test.run", "^TestUpdateFromSeveralProcessesLosesNothing$")
		c.Env = append(os.Environ(), fmt.Sprintf("CONFIG_TEST_WRITER=w%d", i))
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, c)
	}
	for _, c := range cmds {
		if err := c.Wait(); err != nil {
			t.Fatal(err)
		}
	}
	c, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.GroupLabels) != procs*writes {
		t.Fatalf("%d of %d changes survived", len(c.GroupLabels), procs*writes)
	}
}

// A server and a command both hold the settings they read at their start. A
// save by one must not put its old copy of the other's fields back.
func TestUpdateStartsFromTheFile(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	first := &Config{Site: "https://x.example", Token: "old"}
	if err := first.Save(); err != nil {
		t.Fatal(err)
	}
	server, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	command, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Update(func(c *Config) error { c.Token = "new"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := server.Update(func(c *Config) error { c.Locale = "ko"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := server.Update(func(c *Config) error { c.Token = "x"; return os.ErrInvalid }); err == nil {
		t.Fatal("a failed change was reported as saved")
	}
	stored, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*Config{stored, server} {
		if c.Token != "new" || c.Locale != "ko" || c.Site != "https://x.example" {
			t.Errorf("token %q, locale %q, site %q; want both changes and nothing else", c.Token, c.Locale, c.Site)
		}
	}
}

func TestUpdateNeverReplacesAnUnreadableDocument(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	c, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(home, "config.json")
	const half = `{"site":"https://x.example","token":`
	if err := os.WriteFile(p, []byte(half), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Update(func(c *Config) error { c.Locale = "ko"; return nil }); err == nil {
		t.Fatal("want an error")
	}
	if raw, _ := os.ReadFile(p); string(raw) != half {
		t.Fatalf("the file was overwritten: %s", raw)
	}
}

func TestLiveFollowsTheFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GADAK_HOME", home)
	first, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	var live Live
	live.Store(first)
	changes := 0
	live.OnChange = func(_, _ *Config) { changes++ }
	if live.Load() != first || changes != 0 {
		t.Fatal("nothing on disk, nothing to replace")
	}

	other, err := LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Update(func(c *Config) error { c.Token = "a"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := live.Load(); got.Token != "a" || changes != 1 {
		t.Fatalf("token %q after %d changes", got.Token, changes)
	}
	// Same size, possibly the same clock tick: still another file.
	if err := other.Update(func(c *Config) error { c.Token = "b"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := live.Load(); got.Token != "b" {
		t.Fatalf("token %q, want the second save", got.Token)
	}

	// Half an edit keeps what was in force.
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got := live.Load(); got.Token != "b" {
			t.Fatalf("token %q after an unreadable save", got.Token)
		}
	}

	var memory Live
	memory.Store(&Config{Token: "given"})
	if got := memory.Load(); got.Token != "given" {
		t.Fatalf("an in-memory config was replaced: %q", got.Token)
	}
}
