package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// seedDocs loads a wiki dataset and creates Confluence spaces, pages, and
// comments. dry prints a plan and never hits the network. refmapPath (GDK-45)
// names the symbol → issue-key map written by a previous --data run; the
// dataset's {{ref:…}} tokens are substituted against it before anything is
// planned or created, so an unresolved token fails here, offline, not halfway
// through a live site.
func (c *Client) seedDocs(path, refmapPath string, dry bool) int {
	data, err := loadDocsDataset(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR load docs dataset: %v\n", err)
		return 1
	}
	var refs map[string]string
	if refmapPath != "" {
		refs, err = loadRefMap(refmapPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "ERROR refmap: %v\n", err)
			return 1
		}
	}
	resolved, err := resolveDocsRefs(data, refs)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR refs: %v\n", err)
		return 1
	}
	if resolved > 0 {
		fmt.Printf("refs: resolved %d symbol(s)\n", resolved)
	}
	return c.seedDocsData(data, dry)
}

func (c *Client) seedDocsData(data *DocsDataset, dry bool) int {
	ordered, err := topoPages(data.Pages)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ERROR page order: %v\n", err)
		return 1
	}

	commentTotal := 0
	for _, p := range ordered {
		commentTotal += len(p.Comments)
	}
	uniqueLabels, pagesWithLabels, labelSlots := labelStats(ordered)

	fmt.Printf("docs plan: %d spaces, %d pages, %d comments\n",
		len(data.Spaces), len(ordered), commentTotal)
	fmt.Printf("label stats: unique=%d pages_with_labels=%d/%d slots=%d\n",
		uniqueLabels, pagesWithLabels, len(ordered), labelSlots)
	for _, s := range data.Spaces {
		fmt.Printf("  space %s — %s\n", s.Key, s.Name)
	}
	bySpace := map[string]int{}
	for _, p := range ordered {
		bySpace[p.Space]++
		parentNote := ""
		if p.Parent != "" {
			parentNote = " (parent: " + p.Parent + ")"
		}
		labNote := ""
		if len(p.Labels) > 0 {
			labNote = " labels=[" + strings.Join(p.Labels, ",") + "]"
		}
		fmt.Printf("  page [%s] %s%s  comments=%d%s\n", p.Space, p.Title, parentNote, len(p.Comments), labNote)
	}
	if dry {
		fmt.Printf("dry-run: no Confluence calls\n")
		return 0
	}

	// Ensure spaces.
	spaceIDs := make(map[string]string) // key → id
	for _, s := range data.Spaces {
		id, ok := c.ensureSpace(s.Key, s.Name)
		if !ok {
			fmt.Fprintf(os.Stderr, "ERROR ensure space %s\n", s.Key)
			return 1
		}
		spaceIDs[s.Key] = id
		c.pace()
	}

	// page title → content id within a space
	ids := make(map[string]string) // space+"\x00"+title → id
	created, skipped, commentsMade, labelsAdded := 0, 0, 0, 0

	for _, p := range ordered {
		key := p.Space + "\x00" + p.Title
		var id string
		if existing, ok := c.findPage(spaceIDs[p.Space], p.Title); ok && existing != "" {
			fmt.Printf("  skip existing page [%s] %s (id %s)\n", p.Space, p.Title, existing)
			ids[key] = existing
			id = existing
			skipped++
			c.pace()
		} else {
			c.pace()

			var parentID string
			if p.Parent != "" {
				parentID = ids[p.Space+"\x00"+p.Parent]
				if parentID == "" {
					fmt.Fprintf(os.Stderr, "ERROR missing parent id for %q under %q\n", p.Title, p.Parent)
					return 1
				}
			}
			newID, ok := c.createPage(spaceIDs[p.Space], p.Title, parentID, p.BodyStorage)
			if !ok || newID == "" {
				fmt.Fprintf(os.Stderr, "ERROR create page [%s] %s\n", p.Space, p.Title)
				return 1
			}
			ids[key] = newID
			id = newID
			created++
			fmt.Printf("  created page [%s] %s (id %s)\n", p.Space, p.Title, id)
			c.pace()

			for _, cm := range p.Comments {
				if c.createComment(id, cm.BodyStorage) {
					commentsMade++
				}
				c.pace()
			}
		}

		// Labels apply to both newly created and already-seeded pages.
		if len(p.Labels) > 0 {
			n, ok := c.ensurePageLabels(id, p.Labels)
			if !ok {
				fmt.Fprintf(os.Stderr, "ERROR labels on [%s] %s\n", p.Space, p.Title)
				return 1
			}
			labelsAdded += n
			if n > 0 {
				fmt.Printf("  labels +%d on [%s] %s\n", n, p.Space, p.Title)
			}
			c.pace()
		}
	}

	fmt.Printf("done. pages created=%d skipped=%d comments=%d labels_added=%d\n",
		created, skipped, commentsMade, labelsAdded)
	return 0
}

// labelStats returns unique label count, pages with ≥1 label, and total label slots.
func labelStats(pages []DocsPage) (unique, withLabels, slots int) {
	seen := map[string]bool{}
	for _, p := range pages {
		if len(p.Labels) == 0 {
			continue
		}
		withLabels++
		for _, l := range p.Labels {
			slots++
			if !seen[l] {
				seen[l] = true
				unique++
			}
		}
	}
	return unique, withLabels, slots
}

// ensurePageLabels GETs existing labels and POSTs only the missing ones
// (idempotent; never deletes). Returns the number of labels posted.
func (c *Client) ensurePageLabels(pageID string, want []string) (added int, ok bool) {
	if len(want) == 0 {
		return 0, true
	}
	existing, ok := c.listPageLabels(pageID)
	if !ok {
		return 0, false
	}
	have := map[string]bool{}
	for _, n := range existing {
		have[strings.ToLower(n)] = true
	}
	var missing []map[string]string
	for _, name := range want {
		name = strings.TrimSpace(name)
		if name == "" || have[strings.ToLower(name)] {
			continue
		}
		missing = append(missing, map[string]string{
			"prefix": "global",
			"name":   name,
		})
		have[strings.ToLower(name)] = true // de-dupe within want
	}
	if len(missing) == 0 {
		return 0, true
	}
	if !c.addPageLabels(pageID, missing) {
		return 0, false
	}
	return len(missing), true
}

func (c *Client) listPageLabels(pageID string) ([]string, bool) {
	var res struct {
		Results []struct {
			Name string `json:"name"`
		} `json:"results"`
	}
	path := "/wiki/api/v2/pages/" + url.PathEscape(pageID) + "/labels?limit=250"
	if !c.call("GET", path, nil, &res) {
		return nil, false
	}
	out := make([]string, 0, len(res.Results))
	for _, r := range res.Results {
		if r.Name != "" {
			out = append(out, r.Name)
		}
	}
	return out, true
}

func (c *Client) addPageLabels(pageID string, labels []map[string]string) bool {
	path := "/wiki/rest/api/content/" + url.PathEscape(pageID) + "/label"
	return c.call("POST", path, labels, nil)
}

// topoPages returns pages in parent-before-child order. Detects missing parents
// and cycles.
func topoPages(pages []DocsPage) ([]DocsPage, error) {
	type key struct{ space, title string }
	byKey := make(map[key]*DocsPage, len(pages))
	for i := range pages {
		p := &pages[i]
		k := key{p.Space, p.Title}
		if _, ok := byKey[k]; ok {
			return nil, fmt.Errorf("duplicate page %s / %s", p.Space, p.Title)
		}
		byKey[k] = p
	}
	for _, p := range pages {
		if p.Parent == "" {
			continue
		}
		if _, ok := byKey[key{p.Space, p.Parent}]; !ok {
			return nil, fmt.Errorf("page %q parent %q missing in space %s", p.Title, p.Parent, p.Space)
		}
	}

	// Kahn: indegree = 1 if has parent else 0; edge parent → child.
	children := make(map[key][]key)
	indeg := make(map[key]int, len(pages))
	for k := range byKey {
		indeg[k] = 0
	}
	for k, p := range byKey {
		if p.Parent == "" {
			continue
		}
		pk := key{p.Space, p.Parent}
		children[pk] = append(children[pk], k)
		indeg[k]++
	}

	// Stable queue: original order among ready nodes.
	var queue []key
	seen := make(map[key]bool)
	for i := range pages {
		k := key{pages[i].Space, pages[i].Title}
		if indeg[k] == 0 && !seen[k] {
			queue = append(queue, k)
			seen[k] = true
		}
	}

	out := make([]DocsPage, 0, len(pages))
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		out = append(out, *byKey[k])
		for _, ch := range children[k] {
			indeg[ch]--
			if indeg[ch] == 0 {
				queue = append(queue, ch)
			}
		}
	}
	if len(out) != len(pages) {
		return nil, fmt.Errorf("parent cycle detected (%d of %d ordered)", len(out), len(pages))
	}
	return out, nil
}

func (c *Client) pace() {
	if c.paceDelay <= 0 {
		return
	}
	time.Sleep(c.paceDelay)
}

// ensureSpace finds or creates a space and returns its id, which REST v2 wants
// where v1 took the key. Creating one stays a v1 call: v2 offers it only on sites
// with role-based access control.
func (c *Client) ensureSpace(key, name string) (id string, ok bool) {
	var found struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if !c.call("GET", "/wiki/api/v2/spaces?keys="+url.QueryEscape(key), nil, &found) {
		return "", false
	}
	if len(found.Results) > 0 {
		fmt.Printf("  space %s exists\n", key)
		return found.Results[0].ID, true
	}
	var created struct {
		ID json.Number `json:"id"`
	}
	if !c.call("POST", "/wiki/rest/api/space", map[string]any{
		"key":  key,
		"name": name,
	}, &created) || created.ID == "" {
		return "", false
	}
	fmt.Printf("  space %s created\n", key)
	return created.ID.String(), true
}

func (c *Client) findPage(spaceID, title string) (id string, ok bool) {
	q := url.Values{}
	q.Set("space-id", spaceID)
	q.Set("title", title)
	q.Set("status", "current")
	var res struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	if !c.call("GET", "/wiki/api/v2/pages?"+q.Encode(), nil, &res) {
		return "", false
	}
	if len(res.Results) == 0 {
		return "", true // call ok, not found
	}
	return res.Results[0].ID, true
}

func storageBody(value string) map[string]string {
	return map[string]string{"representation": "storage", "value": value}
}

func (c *Client) createPage(spaceID, title, parentID, body string) (id string, ok bool) {
	payload := map[string]any{
		"spaceId": spaceID,
		"status":  "current",
		"title":   title,
		"body":    storageBody(body),
	}
	if parentID != "" {
		payload["parentId"] = parentID
	}
	var res struct {
		ID string `json:"id"`
	}
	if !c.call("POST", "/wiki/api/v2/pages", payload, &res) {
		return "", false
	}
	return res.ID, true
}

func (c *Client) createComment(pageID, body string) bool {
	return c.call("POST", "/wiki/api/v2/footer-comments",
		map[string]any{"pageId": pageID, "body": storageBody(body)}, nil)
}

// parseRetryAfter returns a wait duration from a Retry-After header value
// (seconds or HTTP-date). Zero means "use default backoff".
func parseRetryAfter(h string) time.Duration {
	h = strings.TrimSpace(h)
	if h == "" {
		return 0
	}
	if sec, err := strconv.Atoi(h); err == nil && sec >= 0 {
		return time.Duration(sec) * time.Second
	}
	if t, err := httpParseDate(h); err == nil {
		d := time.Until(t)
		if d < 0 {
			return 0
		}
		return d
	}
	return 0
}

func httpParseDate(s string) (time.Time, error) {
	// RFC 1123 is what servers usually send.
	return time.Parse(time.RFC1123, s)
}
