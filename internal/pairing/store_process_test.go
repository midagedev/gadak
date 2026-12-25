package pairing

import (
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// GDK-2200: a serve records when a token was used and a shell revokes it. Both
// rewrite the file, and with a lock inside one process only, the later writer
// put back what the earlier one had changed. Here every process mints its own
// tokens, and none may be missing.
func TestStoreChangesFromSeveralProcessesAllSurvive(t *testing.T) {
	const procs, each = 4, 10
	if dir := os.Getenv("PAIRING_TEST_DIR"); dir != "" {
		for i := range each {
			label := fmt.Sprintf("%s-%d", os.Getenv("PAIRING_TEST_NAME"), i)
			if _, _, err := MintScoped(dir, label, ScopeServe, time.Hour, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	dir := t.TempDir()
	var cmds []*exec.Cmd
	for i := range procs {
		c := exec.Command(os.Args[0], "-test.run", "^"+t.Name()+"$")
		c.Env = append(os.Environ(), "PAIRING_TEST_DIR="+dir, fmt.Sprintf("PAIRING_TEST_NAME=p%d", i))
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
	doc, err := readStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Tokens) != procs*each {
		t.Fatalf("%d of %d tokens survived", len(doc.Tokens), procs*each)
	}
}
