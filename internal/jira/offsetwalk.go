package jira

// offsetWalk reads a Server listing by row number while the listing moves
// (GDK-2147). Paging by startAt loses a row whenever one already read leaves
// its place, by deletion or because it changed and went to the end: everything
// behind it moves one forward, and the next page starts one row too far. So
// each page starts on the last row already delivered. If another row stands
// there the listing has moved, and the walk steps back until it meets one it
// knows.
type offsetWalk struct {
	at    int  // the row the next page starts at
	check bool // that row must be one already delivered
	back  int  // rows to step back at the next move, 0 for the default
	seen  map[string]bool
}

// offsetRow is a row's identity in the walk. A row that comes again with a
// newer stamp is a change to deliver, not a repeat.
func offsetRow(iss Issue) string { return iss.ID + "\x00" + iss.Key + "\x00" + iss.Fields.Updated }

// take accepts the page read at w.at and returns its rows not delivered yet.
// done means the listing's end was reached with nothing skipped.
func (w *offsetWalk) take(rows []Issue, total, pageSize int) (fresh []Issue, done bool) {
	if w.check && (len(rows) == 0 || !w.seen[offsetRow(rows[0])]) {
		// Half a page brings new rows along with the skipped ones, so a
		// listing that moves on every request still gets read to its end.
		// It doubles while the walk stays lost.
		if w.back == 0 {
			w.back = max(pageSize/2, 1)
		}
		w.at = max(w.at-w.back, 0)
		w.back *= 2
		w.check = w.at > 0
		return nil, false
	}
	w.back = 0
	if w.seen == nil {
		w.seen = map[string]bool{}
	}
	for _, iss := range rows {
		id := offsetRow(iss)
		if !w.seen[id] {
			w.seen[id] = true
			fresh = append(fresh, iss)
		}
	}
	end := w.at + len(rows)
	if len(rows) == 0 || end >= total {
		return fresh, true
	}
	// A page of one row cannot both overlap and advance.
	w.check = len(rows) > 1
	w.at = end
	if w.check {
		w.at--
	}
	return fresh, false
}
