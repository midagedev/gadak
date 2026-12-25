package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GDK-2159: a description edit built from the cache's copy does not replace
// one somebody wrote since. The whole command is refused with exit 75.

const theirsADF = `{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"theirs"}]}]}`

func wantStaleDescription(t *testing.T, f *fakeJira, err error) {
	t.Helper()
	var coded *exitCodeError
	if !errors.As(err, &coded) || coded.code != 75 {
		t.Fatalf("want exit 75, got %v", err)
	}
	for _, want := range []string{"NMB-1", "Nothing was written", "gadak issue NMB-1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal lacks %q: %v", want, err)
		}
	}
	if f.called("PUT /issue/NMB-1") {
		t.Fatalf("the refused edit reached the origin: %v", f.calls)
	}
}

func TestEditMRefusesDescriptionChangedElsewhere(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.description = theirsADF
	edit := func(args ...string) error {
		_, err := capture(t, func() error { return cmdEdit(append([]string{"NMB-1"}, args...)) })
		return err
	}

	// A rehearsal refuses too, and leaves the cache as the real run finds it.
	err := edit("-m", "mine", "--dry-run")
	wantStaleDescription(t, f, err)
	if !strings.HasPrefix(err.Error(), "dry run: ") || !strings.Contains(err.Error(), "gadak sync --issue NMB-1") {
		t.Errorf("dry-run refusal: %v", err)
	}
	err = edit("-m", "mine", "--summary", "also mine")
	wantStaleDescription(t, f, err)
	if !strings.Contains(err.Error(), "--force-plain") {
		t.Errorf("refusal does not name the flag: %v", err)
	}
	// The refusal brought their text into the cache.
	out, err := capture(t, func() error { return cmdIssue([]string{"NMB-1"}) })
	if err != nil || !strings.Contains(out, "theirs") {
		t.Fatalf("issue after the refusal: %v\n%s", err, out)
	}
	if err := edit("-m", "theirs\n\nand mine"); err != nil {
		t.Fatalf("edit from the text just read: %v", err)
	}
	// The cache holds what was just written: the next edit goes through.
	if err := edit("-m", "theirs\n\nand mine\n\nagain"); err != nil {
		t.Fatalf("second edit in a row: %v", err)
	}
}

func TestEditForcePlainReplacesDescriptionChangedElsewhere(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.description = theirsADF
	if _, err := capture(t, func() error { return cmdEdit([]string{"NMB-1", "-m", "mine", "--force-plain"}) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.bodies["PUT /issue/NMB-1"], `"text":"mine"`) {
		t.Fatalf("PUT %s", f.bodies["PUT /issue/NMB-1"])
	}
}

func TestEditBatchAndADFFileRefuseDescriptionChangedElsewhere(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.description = theirsADF

	for _, args := range [][]string{{"--batch", "-", "--dry-run"}, {"--batch", "-"}} {
		withStdin(t, `{"key":"NMB-1","description":"mine","summary":"also mine"}`+"\n")
		out, err := capture(t, func() error { return cmdEdit(args) })
		if err == nil || !strings.Contains(out, "Nothing was written") || f.called("PUT /issue/NMB-1") {
			t.Fatalf("%v: %v %s %v", args, err, out, f.calls)
		}
	}

	path := filepath.Join(t.TempDir(), "body.json")
	if err := os.WriteFile(path, []byte(nmb1DescriptionADF), 0o600); err != nil {
		t.Fatal(err)
	}
	f.description = strings.Replace(theirsADF, "theirs", "theirs again", 1)
	_, err := capture(t, func() error { return cmdEdit([]string{"NMB-1", "--adf-file", path}) })
	wantStaleDescription(t, f, err)
}

// The text the origin already holds is not written again; the rest of the
// command is.
func TestEditMSkipsTextTheOriginHolds(t *testing.T) {
	f := newFakeJira(t)
	mirror(t, f.URL)
	f.description = theirsADF
	if _, err := capture(t, func() error { return cmdEdit([]string{"NMB-1", "-m", "theirs"}) }); err != nil || f.called("PUT /issue/NMB-1") {
		t.Fatalf("%v %v", err, f.calls)
	}
	if _, err := capture(t, func() error { return cmdEdit([]string{"NMB-1", "-m", "theirs", "--summary", "s"}) }); err != nil {
		t.Fatal(err)
	}
	if got := f.bodies["PUT /issue/NMB-1"]; got != `{"fields":{"summary":"s"}}` {
		t.Fatalf("PUT %s", got)
	}
}
