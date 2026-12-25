package store

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// githubPRURL matches a GitHub pull-request URL. Origin-agnostic on purpose:
// a Linear issue carries these as URL attachments (its GitHub integration, its
// attachmentLinkGitHubPR mutation, or a hand-pasted link all store the same
// URL shape — verified live 2026-08-21, GDK-495), and a hand-attached link on
// any other origin earns the same treatment.
var githubPRURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/(\d+)(?:[/?#]|$)`)

// prLinksFromAttachments derives the linked_prs payload from mirrored
// URL attachments and PR-shaped remote links when no plugin enrichment
// supplies one. The enrichment (kind='prs') stays the winner: it can carry
// state and author, which a bare URL cannot.
// LinkedPR is one GitHub pull request derived from the mirror (dev_links
// and/or a PR-shaped URL attachment or remote link).
type LinkedPR struct {
	Number int     `json:"number"`
	Title  string  `json:"title"`
	URL    string  `json:"url"`
	State  string  `json:"state"`
	Repo   *string `json:"repo"`
	Author *string `json:"author"`
	// LinkedBy / LinkedByID name who attached the link (dev_links actor,
	// GDK-589) — a different axis from Author: a bot linking a human's PR
	// keeps both. Absent for URL attachments, which carry no actor.
	LinkedBy   *string `json:"linked_by,omitempty"`
	LinkedByID *string `json:"linked_by_id,omitempty"`
}

// ListLinkedPRs merges the three mirrored PR sources: dev_links (the
// origin's development panel, GDK-497 — carries a state), PR-shaped URL
// attachments (GDK-495 — carry none), and PR-shaped remote links (GDK-530 —
// `gadak link KEY <url>` writes those on the built-in origin, and they carry
// no state either). Deduped by URL, dev_links winning, because a stated
// status beats an inferred blank; attachments and remote links tie, so the
// order between them is cosmetic (one URL cannot be both on the same
// origin). githubPRURL is the single PR-shape owner all three flow through.
func ListLinkedPRs(devLinks []DevLink, attachments []DetailAttachment, refs []RemoteLink) []LinkedPR {
	var prs []LinkedPR
	seen := map[string]bool{}
	add := func(url, title, state, linkedBy, linkedByID string) {
		var repo *string
		number := 0
		if m := githubPRURL.FindStringSubmatch(url); m != nil {
			if n, err := strconv.Atoi(m[2]); err == nil {
				number = n
			}
			r := m[1]
			repo = &r
		}
		prs = append(prs, LinkedPR{
			Number: number, Title: title, URL: url, State: state, Repo: repo,
			LinkedBy: nilIfEmptyStr(linkedBy), LinkedByID: nilIfEmptyStr(linkedByID),
		})
		seen[url] = true
	}
	for _, l := range devLinks {
		if l.Kind != "pullrequest" || seen[l.URL] {
			continue
		}
		add(l.URL, l.Title, strings.ToLower(l.Status), l.ActorName, l.Actor)
	}
	for _, a := range attachments {
		if seen[a.URL] || githubPRURL.FindStringSubmatch(a.URL) == nil {
			continue
		}
		add(a.URL, a.Filename, "", "", "")
	}
	for _, r := range refs {
		if seen[r.URL] || githubPRURL.FindStringSubmatch(r.URL) == nil {
			continue
		}
		// A remote link carries a curated title (`link --title`), unlike an
		// attachment's filename — still no state.
		add(r.URL, r.Title, "", "", "")
	}
	return prs
}

// MergedPRLinks is ListLinkedPRs encoded as the linked_prs JSON array.
// Empty input returns nil so omitempty callers can drop the field.
func MergedPRLinks(devLinks []DevLink, attachments []DetailAttachment, refs []RemoteLink) json.RawMessage {
	prs := ListLinkedPRs(devLinks, attachments, refs)
	if prs == nil {
		return nil
	}
	raw, err := json.Marshal(prs)
	if err != nil {
		return nil
	}
	return raw
}
