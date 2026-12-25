package filelock

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Several processes each add one to a number in a file. Without the lock the
// total comes out short.
func TestLockSerialisesProcesses(t *testing.T) {
	const procs, adds = 4, 25
	if p := os.Getenv("FILELOCK_TEST_FILE"); p != "" {
		for range adds {
			unlock, err := Lock(p)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(p)
			n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			time.Sleep(time.Millisecond)
			if err := os.WriteFile(p, []byte(strconv.Itoa(n+1)), 0o600); err != nil {
				t.Fatal(err)
			}
			unlock()
		}
		return
	}
	p := filepath.Join(t.TempDir(), "n")
	var cmds []*exec.Cmd
	for range procs {
		c := exec.Command(os.Args[0], "-test.run", "^TestLockSerialisesProcesses$")
		c.Env = append(os.Environ(), "FILELOCK_TEST_FILE="+p)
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
	b, _ := os.ReadFile(p)
	if got := string(b); got != strconv.Itoa(procs*adds) {
		t.Fatalf("counted %s, want %d", got, procs*adds)
	}
}

func TestLockGivesUpOnAHolderThatNeverLetsGo(t *testing.T) {
	defer func(d time.Duration) { waitLimit = d }(waitLimit)
	waitLimit = 50 * time.Millisecond
	p := filepath.Join(t.TempDir(), "x")
	unlock, err := Lock(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(p); err == nil {
		t.Fatal("a second Lock must not succeed while the first is held")
	}
	unlock()
	again, err := Lock(p)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	again()
}
