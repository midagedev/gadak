package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// GDK-2175: a person by name reaches the view; one nobody knows is an error,
// not a window that shows everything.
func TestShowJQLKnowsPeopleByName(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db := demoDB(t)
	cr := callToolRaw(t, db, toolShow, map[string]any{"jql": `assignee = "Dana Whitfield"`})
	if cr.IsError || !strings.Contains(cr.Content[0].Text, "as=demo-dana") {
		t.Errorf("by name: %+v", cr)
	}
	cr = callToolRaw(t, db, toolShow, map[string]any{"jql": `assignee = "Zed Nobody"`})
	if !cr.IsError || !strings.Contains(cr.Content[0].Text, "Zed Nobody") {
		t.Errorf("unknown person: %+v", cr)
	}
}

// GDK-2177.
func TestSearchTotalIsNotTheLimit(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	var few, all struct {
		Total     int  `json:"total"`
		Truncated bool `json:"truncated"`
	}
	db := demoDB(t)
	for limit, into := range map[int]any{5: &few, 1000: &all} {
		cr := callToolRaw(t, db, toolSearch, map[string]any{"query": "the", "limit": limit})
		if err := json.Unmarshal([]byte(cr.Content[0].Text), into); err != nil {
			t.Fatal(err)
		}
	}
	if few.Total != all.Total || !few.Truncated || all.Truncated {
		t.Errorf("limit 5: %+v, limit 1000: %+v", few, all)
	}
}
