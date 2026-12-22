package term

import "regexp"

/*
 * Questions in a replay (GDK-2121).
 *
 * A program asks the terminal things by printing: where the cursor is, what
 * the terminal can do, what colour the ground is. The answer comes back as
 * input. The ring keeps those bytes like any other, so a pane that replayed
 * them answered again, long after the program that asked was gone, and the
 * answer was typed into whatever was running now: `3;88R` at a bash prompt.
 *
 * So a replay leaves out what a client has already answered. What was printed
 * while nobody was attached is still waiting for its answer and stays.
 */

// answeredQueries matches the sequences that a terminal replies to. A set
// that shares its final byte with a query (CSI > 4 n, CSI 22 t) must not match.
var answeredQueries = regexp.MustCompile(`\x1b(?:` +
	`\[(?:` +
	`\??[0-9;]*n` + // DSR, DECXCPR
	`|[>=]?[0-9;]*c` + // DA1, DA2, DA3
	`|\??[0-9;]*\$p` + // DECRQM
	`|>[0-9;]*q` + // XTVERSION
	`|\?u` + // kitty keyboard flags
	`|(?:1[13-689]|2[01])(?:;[0-9]*)*t` + // window reports
	`)` +
	`|\](?:4|5|1[0-9]|52);[^\x07\x1b]*\?(?:\x07|\x1b\\)` + // colours, clipboard
	`|P[$+]q[^\x07\x1b]*\x1b\\` + // DECRQSS, XTGETTCAP
	`)`)

// replayFor is the ring's content for a new attachment. `answered` is how many
// of its first bytes were sent to a client when they were printed.
func replayFor(ring []byte, answered int) []byte {
	answered = max(0, min(answered, len(ring)))
	out := answeredQueries.ReplaceAll(ring[:answered], nil)
	return append(out, ring[answered:]...)
}
