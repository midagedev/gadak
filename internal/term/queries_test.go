package term

import "testing"

func TestReplayForLeavesOutAnsweredQueries(t *testing.T) {
	for _, q := range []string{
		"\x1b[6n", "\x1b[5n", "\x1b[?6n", "\x1b[?996n", "\x1b[c", "\x1b[0c", "\x1b[>c", "\x1b[=c",
		"\x1b[?2026$p", "\x1b[4$p", "\x1b[>q", "\x1b[>0q", "\x1b[?u", "\x1b[14t", "\x1b[18t", "\x1b[21t", "\x1b[14;2t",
		"\x1b]10;?\x07", "\x1b]11;?\x1b\\", "\x1b]4;1;?\x07", "\x1bP$qm\x1b\\", "\x1bP+q544e\x1b\\",
	} {
		if got := string(replayFor([]byte("a"+q+"가"), 100)); got != "a가" {
			t.Errorf("answered %q: replay %q, want it left out", q, got)
		}
		if got := string(replayFor([]byte("a"+q+"가"), 1)); got != "a"+q+"가" {
			t.Errorf("unanswered %q: replay %q, want it kept", q, got)
		}
	}
	for _, keep := range []string{
		"\x1b[31mred\x1b[0m", "\x1b[>4n", "\x1b[>4;2m", "\x1b[22;0t", "\x1b[23t", "\x1b[8;24;80t", "\x1b[2 q", "\x1b[>1u", "\x1b[<u", "\x1b[u",
		"\x1b[?25h", "\x1b[!p", "\x1b[61\"p", "\x1b]0;what?\x07", "\x1b]8;;https://example.com/?\x07", "\x1b]10;#ffffff\x07", "\x1b]52;c;aGk=", "\x1b]520;x\x07",
		"\x1b[6", "plain 6n ?", "\xff\xfe\x1b[1m",
	} {
		if got := string(replayFor([]byte(keep), len(keep))); got != keep {
			t.Errorf("replay of %q = %q, want it unchanged", keep, got)
		}
	}
}

// Opening a pane again must not put an old text on the clipboard (GDK-2126).
func TestReplayForLeavesOutCopies(t *testing.T) {
	const query = "\x1b[6n"
	for _, c := range []string{"\x1b]52;c;aGk=\x07", "\x1b]52;;aGk=\x1b\\", "\x1b]52;c;?\x07"} {
		ring := "a" + query + c + "b" + c + query + "c"
		first, second := len("a"+query), len("a"+query+c+"b"+c)
		for answered := range len(ring) + 1 {
			want := "a"
			if answered < first {
				want += query
			}
			want += "b"
			if answered < second+len(query) {
				want += query
			}
			// Where the cut goes through a query, that query was not answered as a whole.
			if got := string(replayFor([]byte(ring), answered)); got != want+"c" {
				t.Errorf("%q with %d bytes answered: replay %q, want %q", c, answered, got, want+"c")
			}
		}
	}
}
