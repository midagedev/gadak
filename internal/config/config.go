// Package config loads and saves ~/.gadak/config.json.
//
// Credentials (email/token) share the file with the site settings, but they
// never reach the database, a log line, or a snapshot (constitution article 8).
// The file is written 0600.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/midagedev/gadak/internal/atomicfile"
	"github.com/midagedev/gadak/internal/fsperm"
	"github.com/midagedev/gadak/internal/pairing"
)

// Member is one entry of the static member directory injected through settings.
// It merges into bootstrap's members[], which is what gives an avatar its ring,
// tooltip, and team preset.
type Member struct {
	Email         string `json:"email"`
	Name          string `json:"name,omitempty"`
	DisplayName   string `json:"display_name,omitempty"`
	Group         string `json:"group,omitempty"`
	Department    string `json:"department,omitempty"`
	JobRole       string `json:"job_role,omitempty"`
	JiraAccountID string `json:"jira_account_id,omitempty"`
	AvatarURL     string `json:"avatar_url,omitempty"`
}

// GroupRule classifies an issue into a group. Rules are read top-down and the
// first match wins. Conditions AND together; the list inside one condition ORs.
// An empty condition is always true. For classification that does not fit
// these three lists, set GroupQuery instead of growing this struct.
type GroupRule struct {
	Group      string   `json:"group"`
	Projects   []string `json:"projects,omitempty"`
	Labels     []string `json:"labels,omitempty"`
	Components []string `json:"components,omitempty"`
}

// Product is the product bucket a group maps to.
type Product struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

// Config is the on-disk profile document (~/.gadak/config.json, or
// ~/.gadak/profiles/<name>/config.json). Credentials share this file with
// site settings but never reach the database, a log, or a snapshot; the file
// is written 0600.
type Config struct {
	// Kind names the origin's type: OriginJira, OriginJiraServer,
	// OriginLinear, or OriginGadak (GDK-1279, GDK-1635). Read it through OriginType(), which also
	// understands the values this field carried before that split —
	// "standalone" (now OriginGadak), and empty or "connected" (a
	// Jira-family site, derived from the credential). Those keep being
	// accepted forever: the mirror is a throwaway cache, but this file
	// is not.
	//
	// Where the origin *is* — in this process or across a serve API — is
	// the other axis, and Transport() answers it. Do not store "local"
	// here: it is a transport value, and it says nothing about which
	// tracker the origin is.
	Kind string `json:"kind,omitempty"`

	// Frozen stops every request to this workspace's origin — pulls and
	// writes alike (GDK-507). A scrubbed fixture with a live credential
	// decontaminates itself the moment something opens it (GDK-181), and the
	// same live credential could create real issues on the origin; both are
	// refused at the client mint (origin.ErrWorkspaceFrozen). Demo, recording
	// and screenshot workspaces set this. Mirror reads are unaffected.
	Frozen bool `json:"frozen,omitempty"`

	// The credential and what it connects to. Token is never copied out of this file.
	// A built-in workspace leaves these empty.
	Site     string   `json:"site,omitempty"` // https://your-site.atlassian.net
	Email    string   `json:"email,omitempty"`
	Token    string   `json:"token,omitempty"`
	Projects []string `json:"projects,omitempty"`

	// DevStatus turns on development-panel mirroring (GDK-496/497): sync
	// fetches each changed issue's dev-status (pull requests) from the origin
	// into dev_links. Off by default on a connected Cloud workspace — that
	// path calls Jira's internal /rest/dev-status API (Atlassian marks it
	// unstable) and adds per-issue requests. Built-in / issuetap always
	// fetches regardless of this flag (GDK-536): the panel is local.
	DevStatus bool `json:"devStatus,omitempty"`

	// RemoteLinks turns on mirroring of a connected Jira site's remote issue
	// links ("web links") into remote_links (GDK-2071). Off by default: Jira
	// answers /remotelink one issue at a time, so it adds a request for every
	// issue a pass fetches. The built-in tracker reads them regardless — that
	// call never leaves the process. Reading only: gadak does not write
	// remote links to a Jira site.
	RemoteLinks bool `json:"remoteLinks,omitempty"`

	// Locale is the display-name language of a built-in workspace's
	// origin ("" | en | ko | ja | de; "" and "en" are both English,
	// GDK-597). It rides EmbeddedConfig into the embedded issuetap, so
	// status / issue-type / field-catalog names — and the agent alias
	// dictionary (GDK-593) — follow it; priority names stay English, like
	// a live Cloud site. A connected workspace ignores it: there the
	// language is the Atlassian account's, not ours.
	Locale string `json:"locale,omitempty"`

	// DefaultProject is the project key used when create omits --project /
	// project_key. Site-bound: never team-exported. Empty means unset.
	DefaultProject string `json:"defaultProject,omitempty"`
	// DefaultIssueTypeID is the Jira issue type id used when create omits
	// --type / issue_type. Stored as id, never a localized display name —
	// a Korean account's "Task" is "작업". Empty means unset. Display names
	// are not a fallback; see DefaultIssueType.
	DefaultIssueTypeID string `json:"defaultIssueTypeId,omitempty"`
	// DefaultIssueType is an optional display label for DefaultIssueTypeID.
	// Resolution never reads this field (names localize per account).
	DefaultIssueType string `json:"defaultIssueType,omitempty"`

	// Result of verifying the credential: when `PUT credential/` last confirmed it
	// against /myself, and who owns it. Unlike the token itself, both may be
	// returned in a response.
	TokenVerifiedAt string `json:"tokenVerifiedAt,omitempty"`
	TokenOwner      string `json:"tokenOwner,omitempty"`
	// TokenExpiresAt is when the stored API token stops working (RFC3339).
	// Set on connect / replace: the date typed from Atlassian's create
	// dialog, or verification time plus 365 days when that field was skipped.
	// There is no Atlassian API for this; the token string is opaque.
	// TokenExpirySource is "user" or "assumed" so a warning can hedge.
	TokenExpiresAt    string `json:"tokenExpiresAt,omitempty"`
	TokenExpirySource string `json:"tokenExpirySource,omitempty"`
	// AccountID is the Jira accountId returned by /myself. Used for feed
	// relevance (assignee/reporter/mention) and self-action filtering. Empty
	// when the credential was never verified against a live site.
	AccountID string `json:"account_id,omitempty"`

	// Sync field mapping (contracts/sync.md, "Field mapping").
	// Fields is the sole on-disk truth. FieldMap/EditableFields exist only as
	// unmarshal targets so LoadFor can migrate a pre-Fields config once.
	Fields []FieldSpec `json:"fields,omitempty"`
	// FieldsAppliedAt is when `gadak fields --apply` last succeeded (RFC3339,
	// millisecond UTC). Mapping lives in Fields; the timestamp lives here too
	// so a regenerated mirror does not lose "when discovery last ran".
	FieldsAppliedAt string `json:"fieldsAppliedAt,omitempty"`
	// FieldMap is a migration-only unmarshal target (alias → customfield id).
	// LoadFor converts it into Fields and clears it; new writes must not set it.
	FieldMap   map[string]string `json:"fieldMap,omitempty"`
	BodyFields []string          `json:"bodyFields,omitempty"` // ADF custom-field ids to fold into FTS
	// EditableFields is a migration-only unmarshal target (alias → field id).
	// LoadFor overlays it onto Fields (legacy wins per alias) and clears it.
	EditableFields map[string]string `json:"editableFields,omitempty"`

	// Optional surfaces carried over from the tool this was extracted from.
	Members    []Member    `json:"members,omitempty"`
	GroupRules []GroupRule `json:"groupRules,omitempty"`
	// GroupQuery is an optional read-only SELECT/WITH run when the derived
	// view is rebuilt (config or sync version change), never on a keystroke.
	// It must return two columns: issue key, group. An empty group string
	// leaves the issue unclassified; NULL (or a missing key) falls through
	// to groupRules and then the assignee's member group. Installation
	// logic belongs in this string, not in gadak source.
	GroupQuery     string             `json:"groupQuery,omitempty"`
	GroupLabels    map[string]string  `json:"groupLabels,omitempty"`
	GroupColors    map[string]string  `json:"groupColors,omitempty"`
	ProductByGroup map[string]Product `json:"productByGroup,omitempty"`
	Features       map[string]bool    `json:"features,omitempty"` // feed/deploy/qa/teamGroups
	QaDashboardURL string             `json:"qaDashboardUrl,omitempty"`

	StaleThresholdHours int `json:"staleThresholdHours,omitempty"` // 0 = the client default (72)

	// AttachmentCacheMB caps the on-disk attachment byte cache. 0 = package
	// default (512 MB); a negative value is treated as 0.
	AttachmentCacheMB int `json:"attachmentCacheMB,omitempty"`
	// AttachmentMaxMB caps one upload to a built-in origin, and the largest
	// file the byte cache will keep. 0 = the defaults; negative = no cap
	// at all, for someone who knows their own disk. A hard-coded
	// ceiling was wrong in both directions — too low for a workspace whose
	// largest file is 884 MiB, too high for a machine someone else can
	// reach over a tailnet — so it is settings, not a constant (GDK-1617).
	AttachmentMaxMB int `json:"attachmentMaxMB,omitempty"`

	// Sync periods in seconds. 0 means use DefaultSyncIntervalSec /
	// DefaultReconcileIntervalSec. Watch re-reads config on each cycle when
	// opts.Reload is set (serve, desktop, and workspace all pass config.Load),
	// so a change applies on the next tick without restarting the process.
	SyncIntervalSec      int `json:"syncIntervalSec,omitempty"`
	ReconcileIntervalSec int `json:"reconcileIntervalSec,omitempty"`
	// SprintIntervalSec is how often a watch loop re-reads boards and
	// sprints when nothing it fetched pointed at one. 0 means
	// DefaultSprintIntervalSec. A value at or under the sync interval is
	// "every tick", the behaviour before the setting existed.
	SprintIntervalSec int `json:"sprintIntervalSec,omitempty"`
	// QuietSpaceIntervalSec is how often a watch loop asks the Confluence
	// spaces that have not changed in a week. 0 means
	// DefaultQuietSpaceIntervalSec. A value at or under the sync interval
	// asks every space every tick, the behaviour before the setting existed.
	QuietSpaceIntervalSec int `json:"quietSpaceIntervalSec,omitempty"`

	// RequestTimeoutSec is how long one request to the origin may take. 0
	// means the 60 s default; GADAK_HTTP_TIMEOUT overrides it for one run
	// (httppolicy.Timeout).
	RequestTimeoutSec int `json:"requestTimeoutSec,omitempty"`

	// Notify enables OS desktop notifications from the sync watch loop after
	// new personal-feed events. Default true when absent; set false to opt out.
	// Pointer so omitempty can distinguish "unset" from explicit false.
	Notify *bool `json:"notify,omitempty"`

	// Appearance is the look of the web/desktop UI. Nil (or empty Theme) means
	// "system" and is not written — the default is not persisted. A pointer so
	// encoding/json omitempty can drop the block; a zero struct would write {}.
	Appearance *Appearance `json:"appearance,omitempty"`

	// UI is the user color-override block (GDK-786/791): token overrides,
	// per-palette overlays, and per-data-key inks. Nil means nothing is
	// overridden and is not written. See uitokens.go for the write contract.
	UI *UIConfig `json:"ui,omitempty"`

	// Actor is the workspace-default acting identity for agent writes to an
	// issuetap origin (GDK-586): the X-Issuetap-Actor slug (the origin
	// accountId, verbatim) plus an optional display name. Nil or empty slug
	// means unset; GADAK_ACTOR wins over it and Claude Code is auto-detected
	// when neither is set (internal/config/actor.go ResolveActor). Nil blocks
	// are not written.
	Actor *ActorConfig `json:"actor,omitempty"`

	// Terminal is the terminal behavior block (GDK-896): which shell a
	// session runs, where it starts, and how the pane renders. Nil means
	// every default and is not written — zero-value = defaults, so
	// existing configs are untouched and no migration exists. Style
	// (font family, size, line height) is deliberately absent: it stays
	// token-owned in ui.tokens.type.terminal.
	Terminal *TerminalConfig `json:"terminal,omitempty"`

	// Memory is the agent-memory pointer: the wiki space `memory add`
	// writes to and `memory search` scopes to. Memory is pages — there is
	// no second write path — so this is a space key, not a new store. Nil
	// means "not chosen": built-in falls back to its seeded space at the
	// verb, connected refuses rather than guess a team-visible space (the
	// fallback sentence lives in cmd; the seeded key belongs to origin,
	// which config cannot import without a cycle).
	Memory *MemoryConfig `json:"memory,omitempty"`

	// Retro is the retrospective tunables block (the --session-gap flag's
	// guide-based default, user-settable). Nil means every default.
	Retro *RetroConfig `json:"retro,omitempty"`

	// Serve is this machine's serve-surface block (GDK-1966): origins whose
	// DNS name the serve answers. Nil means none — the rebinding guard
	// refuses every DNS name, exactly as before this block existed. The
	// Tailscale MagicDNS name is probed at serve start and never stored.
	Serve *ServeConfig `json:"serve,omitempty"`

	// Confluence, when non-nil, enables the wiki-page mirror (second source).
	// Spaces empty means every *global* space — not every space the account can
	// see, which is what this comment used to claim and what a warning written
	// from it went on to tell users. Cloud gives each person a personal space,
	// so an unfiltered listing is mostly noise; personal spaces are mirrored
	// only when named here. The rule itself lives in internal/sync/confluence.go.
	Confluence *ConfluenceConfig `json:"confluence,omitempty"`

	// Linear, when non-nil, enables the Linear issue mirror (third source,
	// writes go through too since 0.16.1, GDK-263 opened the reads). Unlike Confluence it carries its own credential:
	// APIKey is a Linear personal API key and gets the same article-8
	// treatment as Token — never a log line, a snapshot, or a team export
	// (teamconfig classifies the whole block never-export).
	Linear *LinearConfig `json:"linear,omitempty"`

	// dir is the profile directory this Config was loaded from (or will save to).
	// Unexported so it never appears in JSON; set by LoadFor.
	dir string
	// profile is the profile name this Config was loaded for ("" = root).
	// Unexported so it never appears in JSON; set by LoadFor (GDK-677).
	profile string
	// stamp is the file as it was when this Config was read or saved, nil when
	// there was none. Live compares it with the disk.
	stamp os.FileInfo
}

// Workspace kinds. Empty Kind on disk is connected — existing configs keep
// working with no rewrite.
//
// Deprecated vocabulary (GDK-1278): these two values conflated what the
// origin is with where it is. A paired workspace reported KindConnected
// while its origin was a gadak tracker one machine away. Prefer
// OriginType() and Transport(); these constants remain because they are
// still on disk and still on the JSON surface.
const (
	KindConnected  = "connected"
	KindStandalone = "standalone"
)

// Origin types — which tracker this workspace's origin is (GDK-1278). The
// vocabulary is the one the product already used for sources.
const (
	OriginJira   = "jira"
	OriginLinear = "linear"
	OriginGadak  = "gadak" // gadak's own tracker (issuetap), in-process or behind a serve

	// OriginJiraServer is Jira Server / Data Center (GDK-1635). It is a
	// type of its own rather than a flag on OriginJira because the two
	// share a name and little else: REST v2 with no v3, wiki-markup
	// strings where Cloud sends ADF, users keyed by name instead of
	// accountId, attachment bytes under /secure/attachment, and a
	// Personal Access Token where Cloud takes email + API token. A
	// boolean would scatter `if server` across every one of those; a
	// separate type makes each branch a decision someone wrote down.
	OriginJiraServer = "jira-server"
)

// JiraFamily reports whether an origin type speaks a Jira REST API at all
// — Cloud or Server. Use it only where the two genuinely agree (browse
// URLs, "is there an Atlassian credential"); anywhere the shapes differ,
// branch on the type itself, because that is the difference this split
// exists to keep visible.
func JiraFamily(originType string) bool {
	return originType == OriginJira || originType == OriginJiraServer
}

// Transports — how that origin is reached (GDK-1278). The axis is whether
// the call goes in-process or over the serve API, not how far away the
// machine is: a serve on loopback is TransportRemote, because the cost
// model and the capability set follow the transport, not the geography.
const (
	TransportLocal  = "local"
	TransportRemote = "remote"
)

// Appearance is the look block in config.json. Empty Theme means "system".
// Terminal is the terminal dock's own appearance (GDK-1357): empty means
// "dark" — the dock paints the dark palette whatever the app theme, because
// the usual ANSI palette is a dark-ground palette (9 of its 16 colours fall
// under 3.0:1 on paper). "follow" makes the dock take the app's palette.
type Appearance struct {
	Theme    string `json:"theme,omitempty"`
	Terminal string `json:"terminal,omitempty"`
}

// TerminalConfig is the terminal behavior block in config.json (GDK-896).
// Every zero value is a default: Shell "" = $SHELL, else /bin/sh;
// WorkingDir "" = the workspace work dir; Scrollback 0 =
// DefaultTerminalScrollback; CursorBlink false. Scrollback is lines, not
// bytes — the replay ring in internal/term is byte-backed; this is the pane's
// visible-history budget the web renderer materializes.
//
// An older config.json may also hold a renderer, which chose what draws the
// pane. There is one now, so the name is read past and not written back.
type TerminalConfig struct {
	Shell       string `json:"shell,omitempty"`
	WorkingDir  string `json:"workingDir,omitempty"`
	Scrollback  int    `json:"scrollback,omitempty"`
	CursorBlink bool   `json:"cursorBlink,omitempty"`
}

// ConfluenceConfig is the optional wiki-page source. Presence (non-nil) is the
// on switch; same site/email/token as Jira, REST base under /wiki.
type ConfluenceConfig struct {
	Spaces []string `json:"spaces,omitempty"`
}

// MemoryConfig is the agent-memory space pointer: one space key, the wiki
// space the memory verbs own. Empty Space means unset — see the Config.Memory
// field comment for who fills the default and who refuses.
type MemoryConfig struct {
	Space string `json:"space,omitempty"`
}

// LinearConfig is the optional Linear issue source. Presence (non-nil) is the
// on switch, matching ConfluenceConfig. TeamIDs are Linear team uuids (never
// display keys — the same localization/rename hazard as Jira names); empty
// means every team the key can see.
type LinearConfig struct {
	APIKey  string   `json:"apiKey,omitempty"`
	TeamIDs []string `json:"teamIds,omitempty"`
}

// RetroConfig is the retrospective tunables block. SessionGap is the
// read-gap that splits person reads into sessions, as a Go duration string
// ("45m"); empty means the 30m default. The parser and its bounds have one
// owner, retro.ParseSessionGap — every read path parses this value through
// it, so a stored value this package admitted still cannot split wrongly.
type RetroConfig struct {
	SessionGap string `json:"sessionGap,omitempty"`
}

// ServeConfig is the serve-surface block in config.json. PublicURLs lists
// http(s) origins (scheme://host[:port], no path) whose DNS name this
// machine's serve answers — the stored half of --public-url, which flags
// supplement per run. Each name widens the rebinding guard for exactly that
// one Host; membership is the credential (the tailnet is the audience).
type ServeConfig struct {
	PublicURLs []string `json:"publicUrls,omitempty"`
}

// ServePublicURLs is the stored serve.publicUrls, nil-safe.
func (c *Config) ServePublicURLs() []string {
	if c == nil || c.Serve == nil {
		return nil
	}
	return c.Serve.PublicURLs
}

// DefaultRetroSessionGap is what an unset retro.sessionGap means. Every
// surface that prints or defaults the gap names this constant — the CLI
// flag's default and usage line (cmd/gadak/retro.go) and
// EffectiveRetroSessionGap below — so the value lives in this file alone.
const DefaultRetroSessionGap = "30m"

// EffectiveRetroSessionGap is the session-split gap retro runs with when
// nothing more specific was asked: the stored retro.sessionGap, else
// DefaultRetroSessionGap. Nil-safe.
func (c *Config) EffectiveRetroSessionGap() string {
	if c == nil || c.Retro == nil {
		return DefaultRetroSessionGap
	}
	if v := strings.TrimSpace(c.Retro.SessionGap); v != "" {
		return v
	}
	return DefaultRetroSessionGap
}

// FieldSpec is one logical custom field. Jira creates a separate field id per
// board template for the same concept, so one spec can carry several ids; the
// sync coalesces the first filled value (measured fact: 57 of 353 custom field
// names on one large site map to 2+ ids).
type FieldSpec struct {
	Alias string   `json:"alias"`          // stable key: ascii slug of the name, else cf_<id>
	Label string   `json:"label"`          // Jira display name, in the account's language
	IDs   []string `json:"ids"`            // all field ids sharing the name, most-filled first
	Role  string   `json:"role"`           // body | facet | user | plain
	Kind  string   `json:"kind,omitempty"` // editor: option | multi_option | user | version_array | ""
	Auto  bool     `json:"auto,omitempty"` // discovery-owned; regenerated on re-apply
}

// Sync loop defaults and floors. Zero in the file means "use default".
// Floors reject values that would thrash Jira or busy-loop the local process.
const (
	DefaultSyncIntervalSec      = 60   // 1 minute
	DefaultReconcileIntervalSec = 3600 // 1 hour
	MinSyncIntervalSec          = 15   // seconds
	MinReconcileIntervalSec     = 300  // 5 minutes
	// DefaultSprintIntervalSec: boards and sprints change a few times a day,
	// and reading them was three quarters of a quiet tick's Jira requests.
	DefaultSprintIntervalSec = 600 // 10 minutes
	// DefaultQuietSpaceIntervalSec: on a measured workspace three quarters of
	// the Confluence spaces had not changed in a week, and every one of them
	// was asked every minute.
	DefaultQuietSpaceIntervalSec = 3600 // 1 hour
	// MinRequestTimeoutSec: under this an ordinary page of issues fails.
	MinRequestTimeoutSec = 10
)

// EffectiveQuietSpaceIntervalSec returns how long a watch loop leaves a
// Confluence space that has been still for a week before asking it again.
func (c *Config) EffectiveQuietSpaceIntervalSec() int {
	if c == nil || c.QuietSpaceIntervalSec <= 0 {
		return DefaultQuietSpaceIntervalSec
	}
	return c.QuietSpaceIntervalSec
}

// EffectiveSprintIntervalSec returns how long a watch loop lets the board and
// sprint listing stand before reading it again unprompted.
func (c *Config) EffectiveSprintIntervalSec() int {
	if c == nil || c.SprintIntervalSec <= 0 {
		return DefaultSprintIntervalSec
	}
	return c.SprintIntervalSec
}

// EffectiveSyncIntervalSec returns the interval Watch should use.
func (c *Config) EffectiveSyncIntervalSec() int {
	if c == nil || c.SyncIntervalSec <= 0 {
		return DefaultSyncIntervalSec
	}
	return c.SyncIntervalSec
}

// EffectiveReconcileIntervalSec returns the reconcile interval Watch should use.
func (c *Config) EffectiveReconcileIntervalSec() int {
	if c == nil || c.ReconcileIntervalSec <= 0 {
		return DefaultReconcileIntervalSec
	}
	return c.ReconcileIntervalSec
}

// Workspace selection source. WorkspaceSource reports one of these; when the
// kind is SourceEnv, the env variable name is returned alongside.
const (
	SourceFlag    = "flag"
	SourceEnv     = "env"
	SourceStored  = "stored"
	SourceDefault = "default"
)

// storedWorkspaceFile is the home-root file that holds the stored default
// workspace name (GDK-490). It is not config.json: that file is the root
// profile's credential document, rewritten by Config.Save, and lives at the
// same path as the default profile. The stored default is above profile
// selection, so it sits next to profiles/ as its own 0600 file.
const storedWorkspaceFile = "default-workspace"

// profile comes from SetProfile (the --workspace/--profile flag) or, if no
// flag was given, GADAK_WORKSPACE, else GADAK_PROFILE. Empty or "default"
// means the root profile (~/.gadak); anything else
// lives under ~/.gadak/profiles/<name>. Each profile gets its own config.json
// and gadak.db, so two sites can be used side by side without their
// credentials or mirrors colliding.
var (
	profile          string
	workspaceSource  string
	workspaceEnvName string
)

// SetProfile is called by the CLI's --workspace/--profile flag, which wins
// over the env var and the stored default. The source becomes SourceFlag even
// when name is empty.
func SetProfile(name string) {
	profile = name
	workspaceSource = SourceFlag
	workspaceEnvName = ""
}

// Profile is the single owner of workspace resolution: flag > env > stored
// default > root. "" is the root profile. "default" normalizes to "".
func Profile() string {
	name, _, _ := resolveProfile()
	return name
}

// resolveProfile is the body of Profile() / WorkspaceSource(). It is not a
// second owner — both exports project this one decision.
func resolveProfile() (name, kind, envName string) {
	switch workspaceSource {
	case SourceFlag:
		return canonProfile(profile), SourceFlag, ""
	case SourceEnv:
		return canonProfile(profile), SourceEnv, workspaceEnvName
	}
	if stored := readStoredWorkspace(); stored != "" {
		return canonProfile(stored), SourceStored, ""
	}
	kind = workspaceSource
	if kind == "" {
		kind = SourceDefault
	}
	return canonProfile(profile), kind, ""
}

func canonProfile(name string) string {
	if name == "default" {
		return ""
	}
	return name
}

// NormalizeProfile is the display name of a profile: the empty string and
// "default" name the same root profile (Profile() returns "" for it) and
// both serialize as "default". Single owner of that mapping (GDK-619) —
// serve's workspace list, settings' profile display, and sameProfile all
// call this instead of re-spelling the branch.
func NormalizeProfile(name string) string {
	if name == "" {
		return "default"
	}
	return name
}

// WorkspaceSource names what Profile() used: SourceFlag, SourceEnv,
// SourceStored, or SourceDefault. envName is the variable that supplied the
// value when kind is SourceEnv, otherwise "".
func WorkspaceSource() (kind, envName string) {
	_, kind, envName = resolveProfile()
	return
}

// ReloadWorkspaceFromEnv forgets a SetProfile override and reads
// GADAK_WORKSPACE, then GADAK_PROFILE. Empty values are unset. When neither
// is set, Profile() still applies the stored default (then the root). Each
// process main must call this before flags (cmd/gadak does); importing this
// package does not. Tests call it after t.Setenv.
func ReloadWorkspaceFromEnv() {
	if v := os.Getenv("GADAK_WORKSPACE"); v != "" {
		profile = v
		workspaceSource = SourceEnv
		workspaceEnvName = "GADAK_WORKSPACE"
		return
	}
	if v := os.Getenv("GADAK_PROFILE"); v != "" {
		profile = v
		workspaceSource = SourceEnv
		workspaceEnvName = "GADAK_PROFILE"
		return
	}
	profile = ""
	workspaceSource = SourceDefault
	workspaceEnvName = ""
}

// devBuild is set once at boot by each main (SetDevBuild) from
// skillinstall.IsDevBuild — config must not own the version. Off by default,
// so tests and tools that never call it keep ~/.gadak.
var devBuild atomic.Bool

// SetDevBuild tells config whether this binary is a checkout build. A dev
// build's default home is ~/.gadak-dev (DevDirName), not ~/.gadak, so the
// installed release and the checkout never open the same workspace files
// unless GADAK_HOME says so explicitly (GDK-1697; the in-place forward
// migration of GDK-1687 was the incident). Call it before the first
// homeRoot — in practice the first line of main.
func SetDevBuild(dev bool) { devBuild.Store(dev) }

// DevHome reports whether the default home is the dev one (SetDevBuild was
// called with true and GADAK_HOME is unset). doctor prints it.
func DevHome() bool { return devBuild.Load() && Env("HOME") == "" }

// HomeRoot is the directory the default profile lives in: GADAK_HOME, else
// ~/.gadak-dev for a dev build, else ~/.gadak.
func HomeRoot() (string, error) { return homeRoot() }

// homeRoot is GADAK_HOME, else ~/.gadak-dev on a dev build, else ~/.gadak.
// Shared by DirFor and Profiles.
func homeRoot() (string, error) {
	if base := Env("HOME"); base != "" {
		return base, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if devBuild.Load() {
		return filepath.Join(home, DevDirName), nil
	}
	return filepath.Join(home, DirName), nil
}

// maxProfileNameLen is the longest allowed named-profile directory name.
const maxProfileNameLen = 64

// profileNameRe is the only allowed shape for a named profile. Empty and
// "default" are handled separately (they mean the root, not a directory name).
var profileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// validProfileName is the single owner of profile-name checks. Every path
// that turns a name into a directory goes through DirFor, which calls this.
func validProfileName(name string) error {
	if name == "" || name == "default" {
		return nil
	}
	switch {
	case name == "." || name == "..":
		return fmt.Errorf("invalid workspace name %q: cannot be %q", name, name)
	case strings.ContainsRune(name, 0):
		return fmt.Errorf("invalid workspace name %q: contains a null byte", name)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("invalid workspace name %q: contains a path separator", name)
	case len(name) > maxProfileNameLen:
		return fmt.Errorf("invalid workspace name %q: longer than %d characters", name, maxProfileNameLen)
	case !profileNameRe.MatchString(name):
		return fmt.Errorf("invalid workspace name %q: must start with a letter or digit and contain only letters, digits, '.', '_' or '-'", name)
	}
	return nil
}

// DirFor is the config directory for a named profile. "" or "default" means the
// root (GADAK_HOME / ~/.gadak); any other name lives under profiles/<name>.
// Names that fail validProfileName return an error and no path.
func DirFor(profile string) (string, error) {
	if err := validProfileName(profile); err != nil {
		return "", err
	}
	base, err := homeRoot()
	if err != nil {
		return "", err
	}
	if profile == "" || profile == "default" {
		return base, nil
	}
	return filepath.Join(base, "profiles", profile), nil
}

// Dir is GADAK_HOME or ~/.gadak, plus profiles/<name> when a profile is active.
func Dir() (string, error) {
	return DirFor(Profile())
}

// DBPathFor is the SQLite path for the named profile.
func DBPathFor(profile string) (string, error) {
	d, err := DirFor(profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, DBFile), nil
}

// DBPath is the default SQLite path for the active profile.
func DBPath() (string, error) {
	warnUnknownGADAK()
	return DBPathFor(Profile())
}

// AttachmentDirFor is where attachment bytes are cached for the named profile.
func AttachmentDirFor(profile string) (string, error) {
	d, err := DirFor(profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "attachments"), nil
}

// AttachmentDir is where attachment bytes are cached, next to the mirror it
// belongs to (so a profile keeps its own, and deleting a profile takes its cache
// with it).
func AttachmentDir() (string, error) {
	return AttachmentDirFor(Profile())
}

// RequireExistingProfile is the single owner of "may this named profile be
// used without creating it?". The default profile (empty / "default") is
// always allowed so first-run can mint ~/.gadak. A named profile whose
// directory does not exist is an error; names that do exist are listed so
// a typo is obvious.
func RequireExistingProfile() error {
	return requireExistingProfile(Profile())
}

func requireExistingProfile(name string) error {
	if name == "" || name == "default" {
		return nil
	}
	d, err := DirFor(name)
	if err != nil {
		return err
	}
	fi, err := os.Stat(d)
	if err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("workspace %q is not a directory (%s)", name, d)
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	names, listErr := Profiles()
	if listErr != nil {
		names = nil
	}
	sort.Strings(names)
	// --workspace is a global flag and sits before the subcommand; `init
	// --workspace X` is rejected by init's own flag parse (GDK-451), so the
	// recovery hint must be pasteable exactly as printed.
	msg := fmt.Sprintf("workspace %q not found; run gadak --workspace %q init", name, name)
	// A checkout build reads its own home, so a workspace of the installed
	// release is "not found" while it sits untouched next door. Following the
	// init hint there makes a second, empty one (GDK-1830).
	if released := releaseHomeWorkspace(name); released != "" {
		msg = fmt.Sprintf("workspace %q not found in %s, the home this dev build reads; it exists in %s — use the installed gadak, or set GADAK_HOME=%s to open it from here",
			name, "~/"+DevDirName, "~/"+DirName, "~/"+DirName)
	}
	if len(names) > 0 {
		msg += fmt.Sprintf(" (available: %s)", strings.Join(names, ", "))
	}
	return fmt.Errorf("%s", msg)
}

// releaseHomeWorkspace is the directory of workspace name in the installed
// release's home, when this is a dev build reading its own and that directory
// exists. Empty otherwise.
func releaseHomeWorkspace(name string) string {
	if !DevHome() {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, DirName, "profiles", name)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	return dir
}

func storedWorkspacePath() (string, error) {
	base, err := homeRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, storedWorkspaceFile), nil
}

func readStoredWorkspace() string {
	p, err := storedWorkspacePath()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	name := strings.TrimSpace(string(data))
	if name == "" || name == "default" {
		return ""
	}
	return name
}

func writeStoredWorkspace(name string) error {
	p, err := storedWorkspacePath()
	if err != nil {
		return err
	}
	if err := fsperm.EnsurePrivateDir(filepath.Dir(p)); err != nil {
		if errors.Is(err, fsperm.ErrChmod) {
			log.Printf("config: %v", err)
		} else {
			return err
		}
	}
	return atomicfile.WriteFile(p, "default-workspace-*", []byte(name+"\n"))
}

// SetStoredWorkspace writes the home-root stored default used by Profile()
// when no flag or env selected a workspace. Empty and "default" clear it.
// A name whose directory does not exist is refused with the same error
// RequireExistingProfile prints — Profile() must not be pointed at a
// missing workspace that then silently becomes the root.
func SetStoredWorkspace(name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == "default" {
		return ClearStoredWorkspace()
	}
	if err := validProfileName(name); err != nil {
		return err
	}
	if err := requireExistingProfile(name); err != nil {
		return err
	}
	return writeStoredWorkspace(name)
}

// ClearStoredWorkspace removes the stored default so Profile() falls through
// to the root. Missing file is success.
func ClearStoredWorkspace() error {
	p, err := storedWorkspacePath()
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Profiles lists the configured profile names, excluding the default one.
func Profiles() ([]string, error) {
	base, err := homeRoot()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(base, "profiles"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func Path() (string, error) {
	d, err := Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, documentName), nil
}

// LoadFor reads config.json for the named profile. Missing file returns an empty
// Config with dir set (not an error), matching Load's convention.
//
// LoadFor is the single owner of the field-mapping rewrite rule: leftover
// fieldMap/editableFields are always normalized in memory so callers never see
// the legacy shape. A failed Save is a stderr warning, not a load error — a
// read-only home must still serve (the rewrite is a convenience, not a
// precondition). Callers (serve, desktop, MCP, status) must not re-implement
// this tolerate-the-write-failure rule.
func LoadFor(profile string) (*Config, error) {
	d, err := DirFor(profile)
	if err != nil {
		return nil, err
	}
	if profile == "default" {
		// DirFor aliases "default" to the root; the identity follows ("" is
		// the root everywhere Profile() and the serve probe answer it).
		profile = ""
	}
	c, shape, err := readDocument(d, profile)
	if err != nil {
		return nil, err
	}
	if shape != "" {
		p := filepath.Join(d, documentName)
		// Under the lock and from a fresh read, like every other change: the
		// file may have been edited or already migrated since the read above.
		if err := c.Update(func(*Config) error { return nil }); err != nil {
			fmt.Fprintf(os.Stderr, "gadak: %s: migrate field mapping: %v (running with in-memory fields; will retry rewrite on next load)\n", p, err)
		} else {
			fmt.Fprintf(os.Stderr, "gadak: rewrote %s: migrated field mapping from %s to fields\n", p, shape)
		}
	}
	return c, nil
}

// documentName is the settings document inside a profile directory.
const documentName = "config.json"

// readDocument reads dir's config.json as it is on disk now, with leftover
// legacy field keys normalized in memory (shape names them, "" when there
// were none). A missing file is an empty Config bound to dir.
func readDocument(dir, profile string) (c *Config, shape string, err error) {
	p := filepath.Join(dir, documentName)
	c = &Config{dir: dir, profile: profile}
	// Stat before read: a write between the two leaves an older stamp on
	// newer bytes, which costs one more read. The other order would pin the
	// older bytes for good.
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		return c, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return c, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, "", fmt.Errorf("%s: %w", p, err)
	}
	c.stamp = fi
	_, shape = c.NormalizeLegacyFields()
	return c, shape, nil
}

// Load returns an empty Config when the file does not exist; that is not an error.
func Load() (*Config, error) {
	return LoadFor(Profile())
}

// Save writes c as the whole document, over whatever is there. It is for a
// file nobody else holds: test fixtures. Everything that changes a workspace's
// settings goes through Update, which cannot write back a value it read
// before somebody else changed it (TestOnlyUpdateSavesConfig).
//
// The write is atomic, with mode 0600. When c.dir is set (LoadFor),
// the write goes to that profile's config.json; otherwise the active Path().
// The profile directory (and ~/.gadak / GADAK_HOME when writing the default
// profile) is created and owner-writable dirs are tightened to 0700
// (fsperm.EnsurePrivateDir); chmod failures are logged only.
func (c *Config) Save() error {
	p, err := c.path()
	if err != nil {
		return err
	}
	return c.writeTo(p)
}

// path is the file c belongs to, its directory made private: the profile it
// was loaded for, else the active one.
func (c *Config) path() (string, error) {
	var p string
	if c != nil && c.dir != "" {
		p = filepath.Join(c.dir, documentName)
	} else {
		var err error
		p, err = Path()
		if err != nil {
			return "", err
		}
	}
	if err := fsperm.EnsurePrivateDir(filepath.Dir(p)); err != nil {
		if errors.Is(err, fsperm.ErrChmod) {
			log.Printf("config: %v", err)
		} else {
			return "", err
		}
	}
	return p, nil
}

func (c *Config) writeTo(p string) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicfile.WriteFile(p, "config-*.json", data); err != nil {
		return err
	}
	if c.dir != "" {
		c.stamp, _ = os.Stat(p)
	}
	return nil
}

// ApplyVerifiedIdentity stamps the three fields a successful Jira /myself
// call produces. CLI init uses this; the server onboarding path writes the
// same keys inline (internal/server/onboarding.go, write.go) — that package
// is outside this change's file boundary.
func (c *Config) ApplyVerifiedIdentity(accountID, displayName, verifiedAt string) {
	if c == nil {
		return
	}
	c.AccountID = accountID
	c.TokenOwner = displayName
	c.TokenVerifiedAt = verifiedAt
}

// Directory is the profile directory this Config was loaded from (LoadFor).
// Empty on a Config that was never loaded.
func (c *Config) Directory() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// ProfileName is the profile this Config was loaded for (LoadFor); "" is the
// root profile. A Config that was never loaded also answers "" — callers that
// need the active profile as a fallback must check Directory() first, the way
// origin's profileDir does. This exists so a Config loaded for a mounted
// workspace carries its own identity: comparing a probe answer against the
// process-global Profile() routed a mounted workspace's origin calls to the
// primary profile's route (GDK-677).
func (c *Config) ProfileName() string {
	if c == nil {
		return ""
	}
	return c.profile
}

// HasInProcessTracker reports a workspace whose stored kind says its origin
// is gadak's own tracker (issuetap), held on this machine. That is one
// question, and callers keep arriving here with the other two:
//
//   - "which tracker is the origin?" is OriginType() == OriginGadak. A
//     paired workspace answers true there and false here — its origin is
//     the same tracker, one machine away. Gating a verb on this method
//     refuses paired workspaces that should proceed (GDK-1793: project
//     create refused a paired workspace and blamed Jira).
//   - "how is the origin reached?" is Transport(). Note it is not simply
//     this method's inverse: a home machine that minted a pairing gate
//     keeps its `_home` routing token in remote-origin.json, which isPaired
//     reads; Transport() asks this method, never that file (GDK-2170).
//
// Mount, seed, persist, and advertise decisions ask exactly this; the
// which-tracker decisions must not.
func (c *Config) HasInProcessTracker() bool {
	return c != nil && (c.Kind == KindStandalone || c.Kind == OriginGadak)
}

// HasBuiltInOrigin is the pre-split name for HasInProcessTracker. Prefer
// the new name: "built-in" reads like an origin-type question, which this
// is not — OriginType() == OriginGadak is the which-tracker question and
// answers true for a paired workspace, where this answers false. The old
// name is kept for the existing call sites (44 non-test at the GDK-1793
// audit, almost all genuine in-process questions); do not add new ones.
func (c *Config) HasBuiltInOrigin() bool {
	return c.HasInProcessTracker()
}

// isPaired reports a workspace bound to another machine's serve. The
// credential lives in remote-origin.json, never in this file; a malformed
// file reads as "not paired", the same way HasAtlassianCredential treats it.
func (c *Config) isPaired() bool {
	if c == nil {
		return false
	}
	rem, err := pairing.LoadRemote(c.Directory())
	return err == nil && rem != nil
}

// OriginType is OriginJira, OriginJiraServer, OriginLinear, or
// OriginGadak — which tracker this workspace writes through (GDK-1278,
// GDK-1635).
//
// A paired workspace is OriginGadak: the origin it talks to is a gadak
// serve. Whether that serve in turn mirrors Jira is the home machine's
// business, and this side cannot see it — remote-origin.json carries an
// endpoint and a token, nothing about what is behind them.
func (c *Config) OriginType() string {
	if c == nil {
		return OriginJira
	}
	switch c.Kind {
	case OriginGadak, KindStandalone:
		return OriginGadak
	case OriginJira, OriginLinear, OriginJiraServer:
		return c.Kind
	}
	// Empty or "connected": the pre-split vocabulary, so the credential
	// says which tracker it meant. Same precedence origin.Client uses —
	// Linear only when no Atlassian site is configured.
	if c.isPaired() {
		return OriginGadak
	}
	if c.HasLinearCredential() && c.Site == "" {
		return OriginLinear
	}
	return OriginJira
}

// Transport is TransportLocal or TransportRemote — whether origin calls
// run in this process or leave it (GDK-1278). Only gadak's own tracker can be
// local, and only when this machine holds it; a workspace paired to a serve
// has the same origin type and is remote.
func (c *Config) Transport() string {
	if c.HasInProcessTracker() {
		return TransportLocal
	}
	return TransportRemote
}

// WorkspaceKind is KindStandalone or KindConnected. Empty/unknown Kind is
// connected so an existing config.json is unchanged.
func (c *Config) WorkspaceKind() string {
	if c.HasBuiltInOrigin() {
		return KindStandalone
	}
	return KindConnected
}

// HasAtlassianCredential reports whether Jira-family origin writes are
// possible: builtIn, site+email+token, or a pairing remote-origin.json.
// Linear's key is a different origin and is not counted here — callers that
// mean "can I talk to Jira / Confluence / issuetap" use this, not
// HasCredential.
func (c *Config) HasAtlassianCredential() bool {
	if c == nil {
		return false
	}
	if c.HasBuiltInOrigin() {
		return true
	}
	if c.OriginType() == OriginJiraServer {
		// Server authenticates with a base URL and a Personal Access
		// Token; there is no email to require (GDK-1640).
		return c.Site != "" && c.Token != ""
	}
	if c.Site != "" && c.Email != "" && c.Token != "" {
		return true
	}
	// A paired workspace (GDK-433) keeps its credential in remote-origin.json,
	// not here. Counting it in this one place is what heals sync/api/fields/
	// agent writes together (GDK-442: three verbs classified the same paired
	// workspace three different ways). A malformed file reads as "no
	// credential" — the verbs' init hint is wrong then, but a bool cannot
	// carry the better error; Client() surfaces it on actual use.
	return c.isPaired()
}

// HasLinearCredential reports whether Linear origin writes are possible: a
// linear block with an API key. Presence of an empty block is not a
// credential — origin.Linear still refuses a missing key.
func (c *Config) HasLinearCredential() bool {
	return c != nil && c.Linear != nil && strings.TrimSpace(c.Linear.APIKey) != ""
}

// HasCredential reports whether writes and the attachment proxy are possible.
// A built-in workspace has no site token; writes still go through the
// in-process origin, so it reports true. A connected workspace still
// requires site+email+token — that gate is not weakened. A Linear API key
// also counts: Linear writes are possible, so the workspace is configured.
// Jira-only callers that must not treat a Linear key as a site
// token use HasAtlassianCredential.
func (c *Config) HasCredential() bool {
	return c.HasAtlassianCredential() || c.HasLinearCredential()
}

// HasOrigin reports whether this profile names a workspace at all — a
// built-in kind, any Atlassian credential field (a partial site/email/
// token counts: that is a real workspace whose credential is incomplete,
// not a missing workspace), a Linear key, or a pairing remote. It is the
// empty-home gate write verbs fold onto (GDK-943): !HasOrigin answers
// ErrNotConfigured, while a workspace that merely lacks its credential
// keeps the verb's connected dialect (origin's errNeedCredential and the
// built-in-only refusals). HasCredential stays the "can I write"
// question; this is the "is there anything to write to" question.
func (c *Config) HasOrigin() bool {
	if c == nil {
		return false
	}
	if c.Site != "" || c.Email != "" || c.Token != "" {
		return true
	}
	return c.HasCredential()
}

// SyncFrozen is the only question the sync gate asks. Deliberately separate
// from HasCredential: a built-in workspace has a credential by definition
// (see HasCredential), and writes must keep working here.
func (c *Config) SyncFrozen() bool { return c != nil && c.Frozen }

// ProjectMirrored reports whether a write to project key may proceed: an
// empty list means "no explicit scope" and allows any project (GDK-467:
// paired workspaces carry no local Projects copy, and `gadak init
// --local` leaves projects null), a non-empty list is the allowlist.
// This is the single owner of that semantics — the REST create gate and the
// CLI pre-check both delegate here so the surfaces cannot split again
// (GDK-1034: they read the same empty list in opposite directions once).
func (c *Config) ProjectMirrored(key string) bool {
	if c == nil || len(c.Projects) == 0 {
		return true
	}
	return slices.Contains(c.Projects, key)
}

// ErrNotConfigured is the single owner of "this workspace has no origin yet"
// (GDK-454). CLI verbs that refuse because HasCredential is false print this
// — sync, writes, open, api, pairing list, status stderr, init's missing-
// values path. Paired workspaces are configured: HasCredential already
// counts remote-origin.json (GDK-442) and these verbs must not use this
// sentence for them. A Linear apiKey is a credential too: this
// sentence must not fire on a Linear-only workspace.
//
// origin.errNeedCredential is a different error (Client/Wiki construction
// when a connected workspace lacks site/email/token) and is quoted by
// wikiPathStatus; it is not this sentence.
var ErrNotConfigured = errors.New("not configured — run gadak init (Jira), gadak init --local (built-in tracker), or gadak init --pairing-code (another machine's serve)")

// NotConfiguredWith appends a verb-specific addendum to ErrNotConfigured.
func NotConfiguredWith(addendum string) error {
	addendum = strings.TrimSpace(addendum)
	if addendum == "" {
		return ErrNotConfigured
	}
	return fmt.Errorf("%w — %s", ErrNotConfigured, addendum)
}

// NotifyEnabled is true unless the user set notify: false. Absent means on.
func (c *Config) NotifyEnabled() bool {
	if c == nil || c.Notify == nil {
		return true
	}
	return *c.Notify
}

// EffectiveTheme is the UI theme id. Empty on disk means "system".
func (c *Config) EffectiveTheme() string {
	if c == nil || c.Appearance == nil || c.Appearance.Theme == "" {
		return "system"
	}
	return c.Appearance.Theme
}

// EffectiveTerminalAppearance is the terminal dock's appearance with the
// default filled: "dark" unless the block says "follow" (GDK-1357). A stored
// value that is neither — a hand-edited config.json — reads as dark too,
// the way the web parses it; handing the raw string on made the theme
// picker echo it back on its next PUT and take a 400 for a field it never
// touched (v0.20 audit, GDK-1363).
func (c *Config) EffectiveTerminalAppearance() string {
	if c != nil && c.Appearance != nil && c.Appearance.Terminal == TerminalAppearanceFollow {
		return TerminalAppearanceFollow
	}
	return TerminalAppearanceDark
}

// EffectiveLocale is the origin's display-name language (GDK-597). Empty
// on disk means English. Only a built-in workspace consumes it; see
// Locale.
func (c *Config) EffectiveLocale() string {
	if c == nil || c.Locale == "" {
		return "en"
	}
	return c.Locale
}

// MemorySpace is the configured agent-memory space key, trimmed; empty when
// unset. The built-in fallback does not live here — the seeded key belongs
// to internal/origin, which imports this package, so the verbs resolve it
// (cmd/gadak/memory.go memorySpace).
func (c *Config) MemorySpace() string {
	if c == nil || c.Memory == nil {
		return ""
	}
	return strings.TrimSpace(c.Memory.Space)
}

// EffectiveTerminal resolves the terminal behavior block with defaults
// (GDK-896). Nil block (or nil Config) reads as every default, so an
// untouched config and a fresh one answer identically.
func (c *Config) EffectiveTerminal() TerminalConfig {
	t := TerminalConfig{
		Scrollback: DefaultTerminalScrollback,
	}
	if c == nil || c.Terminal == nil {
		return t
	}
	if c.Terminal.Shell != "" {
		t.Shell = c.Terminal.Shell
	}
	if c.Terminal.WorkingDir != "" {
		t.WorkingDir = c.Terminal.WorkingDir
	}
	if c.Terminal.Scrollback != 0 {
		t.Scrollback = c.Terminal.Scrollback
	}
	t.CursorBlink = c.Terminal.CursorBlink
	return t
}

// terminalOrZero is the stored block as an editable value: unset reads as
// the zero struct so a leaf Set can replace one field without baking the
// other fields' effective defaults into storage.
func (c *Config) terminalOrZero() TerminalConfig {
	if c == nil || c.Terminal == nil {
		return TerminalConfig{}
	}
	return *c.Terminal
}

// FieldSpecs returns the effective field specs. After LoadFor, this is Fields.
// In-memory configs that never went through LoadFor (tests, settings PUT)
// may still carry only FieldMap; synthesize the same Label/Role defaults
// the migration writes so those callers keep working until they switch.
func (c *Config) FieldSpecs() []FieldSpec {
	if c == nil {
		return nil
	}
	if len(c.Fields) > 0 {
		return c.Fields
	}
	return synthesizeFromFieldMap(c.FieldMap)
}

// NormalizeLegacyFields converts leftover FieldMap/EditableFields into Fields
// using FieldSpecs() synthesis plus the EditableFields overlay (legacy wins
// per alias) and clears the legacy maps. No disk write — LoadFor persists.
// shape names the keys that were present, for the rewrite log line.
func (c *Config) NormalizeLegacyFields() (changed bool, shape string) {
	if c == nil {
		return false, ""
	}
	var parts []string
	if len(c.FieldMap) > 0 {
		parts = append(parts, "fieldMap")
	}
	if len(c.EditableFields) > 0 {
		parts = append(parts, "editableFields")
	}
	if len(parts) == 0 {
		return false, ""
	}
	if len(c.Fields) > 0 {
		parts = append(parts, "fields")
	}
	c.Fields = overlayEditableFields(cloneFieldSpecs(c.FieldSpecs()), c.EditableFields)
	c.FieldMap = nil
	c.EditableFields = nil
	return true, strings.Join(parts, "+")
}

// synthesizeFromFieldMap is the historical FieldMap → FieldSpec conversion.
// Label defaults to the alias, Role to "facet", Auto false, Kind empty.
func synthesizeFromFieldMap(fm map[string]string) []FieldSpec {
	if len(fm) == 0 {
		return nil
	}
	out := make([]FieldSpec, 0, len(fm))
	aliases := slices.Sorted(maps.Keys(fm))
	for _, alias := range aliases {
		id := fm[alias]
		if id == "" {
			continue
		}
		out = append(out, FieldSpec{
			Alias: alias,
			Label: alias,
			IDs:   []string{id},
			Role:  "facet",
			Auto:  false,
		})
	}
	return out
}

// overlayEditableFields applies the legacy write allowlist onto specs.
// An existing alias keeps Label/Role/Kind and takes the leftover id;
// a new alias is synthesized with the same FieldMap defaults.
func overlayEditableFields(specs []FieldSpec, editable map[string]string) []FieldSpec {
	if len(editable) == 0 {
		return specs
	}
	byAlias := make(map[string]int, len(specs))
	for i, s := range specs {
		if s.Alias != "" {
			byAlias[s.Alias] = i
		}
	}
	aliases := slices.Sorted(maps.Keys(editable))
	for _, alias := range aliases {
		id := editable[alias]
		if alias == "" || id == "" {
			continue
		}
		if i, ok := byAlias[alias]; ok {
			specs[i].IDs = []string{id}
			continue
		}
		specs = append(specs, FieldSpec{
			Alias: alias,
			Label: alias,
			IDs:   []string{id},
			Role:  "facet",
			Auto:  false,
		})
	}
	return specs
}

func cloneFieldSpecs(in []FieldSpec) []FieldSpec {
	if len(in) == 0 {
		return nil
	}
	out := make([]FieldSpec, len(in))
	for i, s := range in {
		out[i] = s
		if s.IDs != nil {
			out[i].IDs = append([]string(nil), s.IDs...)
		}
	}
	return out
}

// CustomFieldsStatus is the object `gadak status --json` and MCP gadak_status
// emit for field-mapping visibility (GDK-522). mapped is the effective spec
// count (FieldSpecs, so a leftover fieldMap still counts). applied_at is
// omitted when discovery has never been recorded. Does not scan the mirror.
func (c *Config) CustomFieldsStatus() map[string]any {
	n := 0
	applied := ""
	if c != nil {
		n = len(c.FieldSpecs())
		applied = c.FieldsAppliedAt
	}
	out := map[string]any{"mapped": n}
	if applied != "" {
		out["applied_at"] = applied
	}
	return out
}

// MirrorsDevLinks reports whether this workspace's sync fills the dev_links
// table at all. It is the single owner of that question (GDK-1496): sync
// asks it to decide whether to fetch, and doctor/status ask it to tell an
// empty table apart from a table that was never filled.
//
// gadak's own tracker — built-in or paired — always mirrors the development
// panel: the read is in-process or one hop, and the DevStatus flag must not
// drain it (GDK-536). A connected Jira is opt-in, because the fetch goes to
// Atlassian's internal /rest/dev-status API and costs a request per issue.
// Linear has no development panel, so it is never on.
func (c *Config) MirrorsDevLinks() bool {
	if c == nil {
		return false
	}
	switch c.OriginType() {
	case OriginGadak:
		return true
	case OriginLinear:
		return false
	}
	return c.DevStatus
}
