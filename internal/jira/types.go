package jira

import (
	"encoding/json"

	"github.com/midagedev/gadak/internal/config"
)

// The payload shapes below are only the parts sync maps. Everything else stays
// in Issue.Raw, which the store keeps as an escape hatch.

type NamedID struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

type User struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
	Email       string `json:"emailAddress"`
	// Name and Key are the Jira Server / Data Center user axis (GDK-1638):
	// a Server user object carries both and both hold the username — there
	// is no accountId key at all in that payload (measured on a live Server
	// 11.3.11). Cloud sends neither.
	Name string `json:"name"`
	Key  string `json:"key"`
	// AccountType is the bot axis (GDK-590): built-in issuetap mints
	// "agent" for the accounts behind X-Issuetap-Actor, Cloud sends "app"
	// for Connect accounts and "atlassian"/"customer" for humans. Judge it
	// only through IsBotAccountType.
	AccountType string `json:"accountType"`
	// TimeZone is the profile's zone name. Only /myself is read for it: it is
	// the zone Jira reads a bare JQL time in.
	TimeZone string `json:"timeZone,omitempty"`
	// The two below are only ever filled by the user search the assignee picker
	// calls; the mirror stores neither.
	AvatarURLs map[string]string `json:"avatarUrls"`
	Active     bool              `json:"active"`
}

// IsBotAccountType is the one bot judgement (GDK-590): "agent" (builtIn
// actor accounts) and "app" (Cloud Connect accounts) are bots, everything
// else — "atlassian", "customer", "" — is a human or unknown. Web, CLI and
// MCP all call this; nothing re-derives it from display names.
func IsBotAccountType(t string) bool { return t == "agent" || t == "app" }

// Avatar is the 48px avatar, or empty when Jira sent none.
func (u User) Avatar() string { return u.AvatarURLs["48x48"] }

// ID answers "the id this origin keys users by" (GDK-1638): Cloud always
// sends accountId and never name; Server never sends accountId and keys the
// user by name. Field presence is therefore the dialect — accountId when set,
// else the Server username, and never a display name. Wire decisions that
// must branch on the deployment itself (the /user/search parameter, the
// assignee PUT body) stay in the Client, keyed on serverDialect().
func (u User) ID() string {
	if u.AccountID != "" {
		return u.AccountID
	}
	return u.Name
}

// Status carries the category because every piece of logic keys on it: names
// come back in the account's display language (contracts/sync.md, "Localization
// hazard").
type Status struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	StatusCategory struct {
		Key string `json:"key"`
	} `json:"statusCategory"`
}

// CommentVisibility is Jira's comment restriction. Type is "role" or
// "group"; Value is the role or group name. Unrestricted comments omit the
// JSON key (nil here). gadak mirrors the fields; it does not compute who
// may read the comment.
type CommentVisibility struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type Comment struct {
	ID         string             `json:"id"`
	Author     User               `json:"author"`
	Body       json.RawMessage    `json:"body"`
	Created    string             `json:"created"`
	Updated    string             `json:"updated"`
	Visibility *CommentVisibility `json:"visibility"`
	JsdPublic  *bool              `json:"jsdPublic"` // nil = key absent; false ≠ absent
}

type CommentPage struct {
	Comments   []Comment `json:"comments"`
	Total      int       `json:"total"`
	MaxResults int       `json:"maxResults"`
	StartAt    int       `json:"startAt"`
}

type Attachment struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
	MimeType string `json:"mimeType"`
	Size     int64  `json:"size"`
	Author   User   `json:"author"`
	Created  string `json:"created"`
	// Content is the absolute URL of the bytes, as the origin states it.
	// Cloud and the built-in tracker also serve /attachment/content/{id},
	// so nothing reads this there; Jira Server has no such route and this
	// is the only address of the file (GDK-1639). Measured shape on
	// 11.3.11: <base>/secure/attachment/{id}/{filename}.
	Content string `json:"content"`
}

type IssueLink struct {
	// ID names this link for DELETE /issueLink/{id}. Only the live GET
	// carries it — the mirror's links rows deliberately do not (GDK-1205).
	ID   string `json:"id"`
	Type struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"type"`
	InwardIssue *struct {
		Key string `json:"key"`
	} `json:"inwardIssue"`
	OutwardIssue *struct {
		Key string `json:"key"`
	} `json:"outwardIssue"`
}

// HistoryItem's FieldID is the stable identifier ("status", "assignee"); Field
// is the display name and is localized.
type HistoryItem struct {
	Field      string `json:"field"`
	FieldID    string `json:"fieldId"`
	From       string `json:"from"`
	FromString string `json:"fromString"`
	To         string `json:"to"`
	ToString   string `json:"toString"`
}

type History struct {
	ID      string        `json:"id"`
	Created string        `json:"created"`
	Author  User          `json:"author"`
	Items   []HistoryItem `json:"items"`
}

// Changelog as returned inline by expand=changelog. Total above len(Histories)
// means it was truncated and the dedicated endpoint has to be paged.
type Changelog struct {
	Total      int       `json:"total"`
	MaxResults int       `json:"maxResults"`
	Histories  []History `json:"histories"`
}

type Fields struct {
	Summary     string          `json:"summary"`
	Description json.RawMessage `json:"description"`
	Environment json.RawMessage `json:"environment"`
	IssueType   NamedID         `json:"issuetype"`
	Status      Status          `json:"status"`
	Priority    *NamedID        `json:"priority"`
	Assignee    *User           `json:"assignee"`
	Reporter    *User           `json:"reporter"`
	Creator     *User           `json:"creator"`
	Project     struct {
		Key string `json:"key"`
	} `json:"project"`
	Parent *struct {
		Key string `json:"key"`
	} `json:"parent"`
	Labels      []string  `json:"labels"`
	Components  []NamedID `json:"components"`
	FixVersions []NamedID `json:"fixVersions"`
	Versions    []NamedID `json:"versions"` // affects versions
	Duedate     string    `json:"duedate"`
	Resolution  *NamedID  `json:"resolution"`
	// Security is the issue security level (id+name). Nil when the
	// payload omits the key (unrestricted). NamedID is the existing
	// {id,name} shape; do not invent a second struct.
	Security   *NamedID     `json:"security"`
	Created    string       `json:"created"`
	Updated    string       `json:"updated"`
	Comment    CommentPage  `json:"comment"`
	Attachment []Attachment `json:"attachment"`
	IssueLinks []IssueLink  `json:"issuelinks"`
}

// Issue keeps the fields object three ways: typed for the mapping, verbatim per
// field id so configured custom fields need no code, and whole as Raw.
type Issue struct {
	ID        string
	Key       string
	Fields    Fields
	Extra     map[string]json.RawMessage
	Raw       json.RawMessage
	Changelog *Changelog
}

func (i *Issue) UnmarshalJSON(b []byte) error {
	var shell struct {
		ID        string          `json:"id"`
		Key       string          `json:"key"`
		Fields    json.RawMessage `json:"fields"`
		Changelog *Changelog      `json:"changelog"`
	}
	if err := json.Unmarshal(b, &shell); err != nil {
		return err
	}
	i.ID, i.Key, i.Changelog = shell.ID, shell.Key, shell.Changelog
	i.Raw = append(json.RawMessage(nil), b...)
	if len(shell.Fields) == 0 {
		return nil
	}
	if err := json.Unmarshal(shell.Fields, &i.Fields); err != nil {
		return err
	}
	return json.Unmarshal(shell.Fields, &i.Extra)
}

// Layout is how Jira stamps timestamps: ISO-8601 with a numeric offset and no
// colon in it, which is why time.RFC3339 does not parse them. The string is
// owned by config (TimeMilli), the single parse owner's table (GDK-1130),
// and aliased here under the name this package's callers know it by.
const Layout = config.TimeMilli

// ISOTime normalizes a Jira timestamp to the ISO-8601 UTC form every stored
// column uses (data-model.md, "Conventions"), so string comparison sorts
// chronologically. An unparseable value passes through untouched. Parsing
// is config.ParseTimestamp's, not a local ladder (GDK-1130).
func ISOTime(s string) string {
	if s == "" {
		return ""
	}
	t, ok := config.ParseTimestamp(s)
	if !ok {
		return s
	}
	return t.Format(config.ISOMilli)
}
