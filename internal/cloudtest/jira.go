package cloudtest

import (
	"net/http"
	"net/url"
	"strings"
)

const v3 = "/rest/api/3"

// jiraRemoved are the Jira routes Atlassian marks deprecated for Cloud. They
// still answer there (2026-12-23), but here they are gone already: gadak must
// not depend on them again (GDK-2130).
var jiraRemoved = map[string]bool{
	v3 + "/priority":         true,
	v3 + "/resolution":       true,
	v3 + "/issue/createmeta": true,
}

// serveJira answers the replacements of jiraRemoved from the fake's old routes
// and reports whether it did.
func (c *cloud) serveJira(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	path := r.URL.Path
	switch {
	case jiraRemoved[path]:
		reply(w, http.StatusGone, obj{"errorMessages": []string{"This deprecated endpoint has been removed."}})
	case path == v3+"/priority/search", path == v3+"/resolution/search":
		var rows []obj
		if decode(w, c.askAt(r, http.MethodGet, strings.TrimSuffix(path, "/search"), nil), &rows) {
			reply(w, http.StatusOK, values(rows))
		}
	case path == v3+"/project/search" && r.URL.Query().Get("action") == "create":
		old := v3 + "/issue/createmeta"
		if keys := r.URL.Query()["keys"]; len(keys) > 0 {
			old += "?projectKeys=" + url.QueryEscape(strings.Join(keys, ","))
		}
		var meta struct {
			Projects []obj `json:"projects"`
		}
		if decode(w, c.askAt(r, http.MethodGet, old, nil), &meta) {
			for _, p := range meta.Projects {
				types, _ := p["issuetypes"].([]any)
				for _, t := range types {
					delete(t.(obj), "untranslatedName") // Cloud leaves it out here
				}
				p["issueTypes"] = types
				delete(p, "issuetypes")
			}
			reply(w, http.StatusOK, values(meta.Projects))
		}
	case path == v3+"/issuetype":
		var meta struct {
			Projects []struct {
				Types []obj `json:"issuetypes"`
			} `json:"projects"`
		}
		if decode(w, c.askAt(r, http.MethodGet, v3+"/issue/createmeta", nil), &meta) {
			rows := []obj{}
			for _, p := range meta.Projects {
				rows = append(rows, p.Types...)
			}
			reply(w, http.StatusOK, rows)
		}
	default:
		return false
	}
	return true
}

func values(rows []obj) obj {
	return obj{"startAt": 0, "maxResults": 100, "total": len(rows), "isLast": true, "values": rows}
}
