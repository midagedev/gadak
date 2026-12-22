package config

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config/tokencheck"
)

// FeatureNames is every optional-surface flag PUT / gadak config accept.
// Unknown keys in a features map are dropped.
var FeatureNames = []string{"feed", "deploy", "qa", "teamGroups"}

// themeIdentRe is the only shape a theme id may have. Palette names belong to
// the web; the server checks form so a new palette does not need a server
// deploy. system / light / dark always match.
var themeIdentRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)

// issueTypeIDRe is a Jira Cloud issue type id (digits). Display names are
// rejected so a Korean account cannot store "Task" and silently miss "작업".
var issueTypeIDRe = regexp.MustCompile(`^[0-9]+$`)

// ValidateDefaultIssueTypeID accepts empty (unset) or a Jira issue type id.
func ValidateDefaultIssueTypeID(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !issueTypeIDRe.MatchString(s) {
		return "", fmt.Errorf("defaultIssueTypeId must be a Jira issue type id (digits), not a display name (got %q)", s)
	}
	return s, nil
}

// validateDefaultIssueType stores an optional display label. Resolution
// never reads this value.
func validateDefaultIssueType(s string) (string, error) {
	return strings.TrimSpace(s), nil
}

// ValidateDefaultProject accepts empty (unset) or a project key with no
// whitespace. Membership in Projects is not checked here — that list can
// be empty ("every project") and can change after the default is set.
func ValidateDefaultProject(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, " \t\n\r") {
		return "", fmt.Errorf("defaultProject must be a project key (got %q)", s)
	}
	return s, nil
}

// validateMemorySpace accepts empty (unset) or one space key with no
// whitespace. Existence is not checked here — the origin answers that on
// the next write (the space-catalog error names what is actually
// available), and the mirrored-spaces warning lives in the catalog
// description instead.
func validateMemorySpace(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if strings.ContainsAny(s, " \t\n\r") {
		return "", fmt.Errorf("memory.space must be one space key (got %q)", s)
	}
	return s, nil
}

// ValidatePublicURLs is the serve.publicUrls / --public-url rule (GDK-1966):
// every entry is an http(s) origin — scheme://host[:port], no path, query, or
// fragment. A name on the finished list is one the rebinding guard steps
// aside for, so a sloppy entry must refuse here rather than silently widen
// nothing (bare host) or answer for more than was meant (a path is not a
// name). A trailing slash alone is tolerated and normalized away; duplicates
// by host (case-insensitively) collapse — the second one admits nothing new.
func ValidatePublicURLs(urls []string) ([]string, error) {
	if urls == nil {
		return []string{}, nil
	}
	out := make([]string, 0, len(urls))
	seen := map[string]bool{}
	for _, raw := range urls {
		u, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			(u.Path != "" && u.Path != "/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("serve.publicUrls entries must be http(s) origins like https://gadak.example.com (got %q)", raw)
		}
		host := strings.ToLower(u.Host)
		if seen[host] {
			continue
		}
		seen[host] = true
		out = append(out, u.Scheme+"://"+host)
	}
	return out, nil
}

// The retro session-gap bounds mirror retro.MinSessionGap / MaxSessionGap.
// config cannot import internal/retro (retro imports config — a cycle), so
// the pair is restated here for the set-time check only; every read path
// parses the stored value through retro.ParseSessionGap, the bounds' one
// owner, so a drift between the two can only ever change when a mistake is
// caught, never how a session splits.
const (
	minRetroSessionGap = 5 * time.Minute
	maxRetroSessionGap = 24 * time.Hour
)

// validateRetroSessionGap accepts empty (unset: the 30m default), or a Go
// duration between 5m and 24h — retro.ParseSessionGap's range. The default
// value itself stores as empty so an untouched config persists no block.
func validateRetroSessionGap(s string) (string, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return "", nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < minRetroSessionGap || d > maxRetroSessionGap {
		return "", fmt.Errorf("retro.sessionGap wants a Go duration between 5m and 24h (for example 30m, 1h30m), got %q", raw)
	}
	if d == 30*time.Minute {
		return "", nil // the default is not persisted
	}
	return raw, nil
}

// projectKeyRe is the Jira Cloud project-key shape: 2–10 uppercase
// alphanumeric characters, starting with a letter. IssueKeyLiteral uses the
// same prefix for ABC-123; the length cap is so a multi-kilobyte all-caps
// string is not stored as a "key" (GDK-809).
var projectKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

// LooksLikeProjectKey reports that shape without case-folding. "Fix" (the
// create --help example) is a summary word; "FIX" / "GDK" look like keys.
func LooksLikeProjectKey(s string) bool {
	return projectKeyRe.MatchString(s)
}

// ValidateProjectKeys is the single choke for the `projects` setting (GDK-809).
// Empty means "every project this account can see". Entries are trimmed and
// upper-cased (same as gadak init). Mixed-case values are refused as display
// names. Load does not call this — a file that already contains an unknown
// key keeps working until the next Set.
func ValidateProjectKeys(keys []string) ([]string, error) {
	if keys == nil {
		return []string{}, nil
	}
	out := make([]string, 0, len(keys))
	seen := map[string]bool{}
	var bad []string
	for _, raw := range keys {
		if strings.IndexFunc(raw, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
			bad = append(bad, fmt.Sprintf("%q", raw))
			continue
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			bad = append(bad, `""`)
			continue
		}
		upper, lower := strings.ToUpper(trimmed), strings.ToLower(trimmed)
		if trimmed != upper && trimmed != lower {
			bad = append(bad, fmt.Sprintf("%q", raw))
			continue
		}
		if !LooksLikeProjectKey(upper) {
			bad = append(bad, fmt.Sprintf("%q", raw))
			continue
		}
		if seen[upper] {
			continue
		}
		seen[upper] = true
		out = append(out, upper)
	}
	if len(bad) > 0 {
		return nil, fmt.Errorf("projects: %s is not a Jira project key (want 2–10 chars A–Z then A–Z0–9, e.g. NMB); empty list mirrors every project", strings.Join(bad, ", "))
	}
	return out, nil
}

// ValidateTheme accepts empty/"system" (stored as "") and any lowercase
// identifier. "system", "light", and "dark" are always valid.
func ValidateTheme(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || s == "system" {
		return "", nil
	}
	if !themeIdentRe.MatchString(s) {
		return "", fmt.Errorf("appearance.theme must be a lowercase identifier [a-z0-9-]{1,32} (got %q)", s)
	}
	return s, nil
}

// localeValues are the locales the issuetap origin serves (its locale
// package). Anything else is rejected loudly rather than silently falling
// back to English.
var localeValues = map[string]bool{"": true, "en": true, "ko": true, "ja": true, "de": true}

// ValidateLocale is validateLocale for callers outside this package — the
// verbs that take a locale as a flag rather than through `config set`
// (cmd/gadak demo --locale). One owner for the accepted set, so a flag
// cannot drift from the setting.
func ValidateLocale(s string) (string, error) { return validateLocale(s) }

// validateLocale accepts "", en, ko, ja, de (GDK-597). Empty stores as the
// zero value so the default is not persisted.
func validateLocale(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !localeValues[s] {
		return "", fmt.Errorf("locale must be one of en, ko, ja, de (or empty for English), not %q", s)
	}
	return s, nil
}

// The terminal dock's appearance values (GDK-1357). Dark is the default and
// stores as the zero value; follow makes the dock take the app palette.
const (
	TerminalAppearanceDark   = "dark"
	TerminalAppearanceFollow = "follow"
)

// validateTerminalAppearance accepts empty or "dark" (both store as the zero
// value — dark is the default) and "follow". Anything else is refused by
// name: a stored value the web does not know would leave the dock in
// whatever the CSS default is, silently.
func validateTerminalAppearance(s string) (string, error) {
	s = strings.TrimSpace(s)
	switch s {
	case "", TerminalAppearanceDark:
		return "", nil
	case TerminalAppearanceFollow:
		return s, nil
	}
	return "", fmt.Errorf("appearance.terminal must be %q (default) or %q (got %q)",
		TerminalAppearanceDark, TerminalAppearanceFollow, s)
}

// ApplyAppearance writes a validated look block onto c. "system" theme and
// "dark" terminal are the defaults and store as zero values, so an untouched
// look never persists a block at all.
func ApplyAppearance(c *Config, a Appearance) error {
	if c == nil {
		return fmt.Errorf("nil config")
	}
	theme, err := ValidateTheme(a.Theme)
	if err != nil {
		return err
	}
	terminal, err := validateTerminalAppearance(a.Terminal)
	if err != nil {
		return err
	}
	a = Appearance{Theme: theme, Terminal: terminal}
	if a == (Appearance{}) {
		c.Appearance = nil
		return nil
	}
	c.Appearance = &a
	return nil
}

// appearanceOrZero is the current look block by value, so a leaf setter
// (`appearance.theme`, `appearance.terminal`) starts from what is stored and
// changes one field — not from an empty block that would drop the other.
func (c *Config) appearanceOrZero() Appearance {
	if c == nil || c.Appearance == nil {
		return Appearance{}
	}
	return *c.Appearance
}

// The terminal behavior block (GDK-896). Defaults named once so the
// catalog descriptions, the validators' messages, and EffectiveTerminal
// cannot drift apart.
const (
	// DefaultTerminalScrollback is the pane scrollback in lines.
	DefaultTerminalScrollback = 5000
	// MinTerminalScrollback / MaxTerminalScrollback bound a stored value.
	MinTerminalScrollback = 200
	MaxTerminalScrollback = 100000

	// DefaultTerminalRenderer draws the terminal pane unless
	// terminal.renderer names another of TerminalRenderers.
	DefaultTerminalRenderer = "xterm"
)

// validateTerminalShell accepts empty (unset: $SHELL, else /bin/sh) or an
// absolute path. Existence is not checked — the config may be edited on
// another machine or before the shell is installed; a missing shell
// surfaces at create time, not here.
func validateTerminalShell(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !filepath.IsAbs(s) {
		return "", fmt.Errorf("terminal.shell must be empty or an absolute path (got %q)", s)
	}
	return s, nil
}

// validateTerminalWorkingDir accepts empty (unset: the workspace work dir)
// or an absolute path. Existence is not checked here; create falls back to
// the default with a log line when the directory is missing.
func validateTerminalWorkingDir(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !filepath.IsAbs(s) {
		return "", fmt.Errorf("terminal.workingDir must be empty or an absolute path (got %q)", s)
	}
	return s, nil
}

// TerminalRenderers are the values of terminal.renderer: xterm.js, and yeoul,
// our own engine with its canvas view (web/src/lib/terminal/yeoul).
var TerminalRenderers = []string{DefaultTerminalRenderer, "yeoul"}

// validateTerminalRenderer accepts "" (default) or one of TerminalRenderers.
// The default is stored as "", so an untouched block stays absent.
func validateTerminalRenderer(name string) (TerminalRenderer, error) {
	if name == "" || name == DefaultTerminalRenderer {
		return "", nil
	}
	if !slices.Contains(TerminalRenderers, name) {
		return "", fmt.Errorf("terminal.renderer must be one of %s (got %q)",
			strings.Join(TerminalRenderers, ", "), name)
	}
	return TerminalRenderer(name), nil
}

// validateTerminalScrollback accepts 0 (default) or [200, 100000] lines.
func validateTerminalScrollback(n int) (int, error) {
	if n == 0 {
		return 0, nil
	}
	if n < MinTerminalScrollback || n > MaxTerminalScrollback {
		return 0, fmt.Errorf("terminal.scrollback must be 0 (default %d) or between %d and %d (got %d)",
			DefaultTerminalScrollback, MinTerminalScrollback, MaxTerminalScrollback, n)
	}
	return n, nil
}

// applyTerminal is the PUT settings / `gadak config set terminal*` rule.
// Every field is validated; the block is stored nil when every field is
// its default, so an untouched config never carries it (zero-value =
// defaults, no migration).
func applyTerminal(c *Config, t TerminalConfig) error {
	if c == nil {
		return fmt.Errorf("nil config")
	}
	shell, err := validateTerminalShell(t.Shell)
	if err != nil {
		return err
	}
	dir, err := validateTerminalWorkingDir(t.WorkingDir)
	if err != nil {
		return err
	}
	scrollback, err := validateTerminalScrollback(t.Scrollback)
	if err != nil {
		return err
	}
	renderer, err := validateTerminalRenderer(string(t.Renderer))
	if err != nil {
		return err
	}
	t = TerminalConfig{
		Shell:       shell,
		WorkingDir:  dir,
		Scrollback:  scrollback,
		CursorBlink: t.CursorBlink,
		Renderer:    renderer,
	}
	if t == (TerminalConfig{}) {
		c.Terminal = nil
		return nil
	}
	c.Terminal = &t
	return nil
}

// ApplyTerminalDisplay sets the two display fields of the terminal block
// and leaves shell and workingDir as stored. It is the only terminal write
// PUT settings/ performs (GDK-1069: that endpoint admits paired serve-scope
// Bearers, so the fields that name the next spawned binary are not on it).
func ApplyTerminalDisplay(c *Config, scrollback int, cursorBlink bool) error {
	if c == nil {
		return fmt.Errorf("nil config")
	}
	next := c.terminalOrZero()
	next.Scrollback = scrollback
	next.CursorBlink = cursorBlink
	return applyTerminal(c, next)
}

// ValidateIntervals is the PUT / gadak config rule for the two watch periods.
// 0 means "use the package default". A positive value below the floor is
// rejected so a typo cannot thrash Jira.
func ValidateIntervals(syncSec, reconcileSec int) error {
	if err := validateInterval("syncIntervalSec", syncSec, MinSyncIntervalSec); err != nil {
		return err
	}
	return validateInterval("reconcileIntervalSec", reconcileSec, MinReconcileIntervalSec)
}

func validateInterval(name string, sec, min int) error {
	if sec < 0 {
		return fmt.Errorf("%s must be 0 (default) or a positive number of seconds", name)
	}
	if sec > 0 && sec < min {
		return fmt.Errorf("%s must be 0 (default) or >= %d (got %d)", name, min, sec)
	}
	return nil
}

// NormalizeFeatures projects the optional-surface flags. An explicit key wins;
// missing keys stay off except feed, which defaults on.
func NormalizeFeatures(set map[string]bool) map[string]bool {
	out := make(map[string]bool, len(FeatureNames))
	for _, name := range FeatureNames {
		if set != nil {
			if v, ok := set[name]; ok {
				out[name] = v
				continue
			}
		}
		out[name] = name == "feed"
	}
	return out
}

// ApplyConfluence is the PUT settings/ confluence rule, shared with
// `gadak config set confluence*`. enabled:false turns the source off;
// enabled:true creates/replaces the block; spaces alone requires it on.
func ApplyConfluence(c *Config, enabled *bool, spaces []string) error {
	if c == nil {
		return fmt.Errorf("nil config")
	}
	if spaces == nil {
		spaces = []string{}
	}
	switch {
	case enabled != nil && !*enabled:
		c.Confluence = nil
		return nil
	case enabled != nil && *enabled:
		c.Confluence = &ConfluenceConfig{Spaces: spaces}
		return nil
	default:
		if c.Confluence == nil {
			return fmt.Errorf("confluence_not_configured")
		}
		cc := *c.Confluence
		cc.Spaces = spaces
		c.Confluence = &cc
		return nil
	}
}

// Setting is one dotted path `gadak config` may get or set. Root is the
// matching PUT /api/settings JSON key so a coverage test can keep the two
// surfaces on one schema.
type Setting struct {
	Path        string
	Root        string
	Description string
	Get         func(*Config) any
	Set         func(*Config, json.RawMessage) error
}

// Settings is the editable-path catalog. Credentials are not on it.
func Settings() []Setting {
	return buildSettings()
}

// SettingByPath looks up one catalog entry. Concrete ui.tokens.<axis>.<name>
// leaves are not enumerated in the catalog listing (that would add one row
// per token and bury the rest of the table); they resolve here from the
// four ui.tokens.<axis>.<name> templates.
func SettingByPath(path string) (Setting, bool) {
	if canonical, ok := settingAliases[path]; ok {
		path = canonical
	}
	for _, s := range buildSettings() {
		if s.Path == path {
			return s, true
		}
	}
	if axis, name, ok := parseUITokenLeafPath(path); ok {
		return uiTokenLeafSetting(axis, name), true
	}
	return Setting{}, false
}

// settingAliases are second spellings of a stored path. The wiki source is
// keyed `confluence` because that is the file's field and the Atlassian
// product it started as — but the Built-in tracker's wiki is not
// Confluence, and every other surface (Settings → Sources, `gadak page`,
// `gadak wiki`, the skill) calls it the wiki. A user on a paired workspace
// typed `wiki` and `spaces` first and got "unknown path" twice (GDK-1289).
// The stored key does not move: aliases resolve here, the echo prints the
// canonical path, and `config list` keeps one row per fact.
var settingAliases = map[string]string{
	"wiki":         "confluence",
	"wiki.enabled": "confluence.enabled",
	"wiki.spaces":  "confluence.spaces",
}

// SettingAliases returns "alias → canonical" pairs in a stable order, for
// the unknown-path listing.
func SettingAliases() []string {
	keys := make([]string, 0, len(settingAliases))
	for k := range settingAliases {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k + " → " + settingAliases[k]
	}
	return out
}

// SettingPaths returns catalog paths in catalog order.
func SettingPaths() []string {
	all := buildSettings()
	out := make([]string, len(all))
	for i, s := range all {
		out[i] = s.Path
	}
	return out
}

func buildSettings() []Setting {
	out := []Setting{
		{
			Path:        "appearance",
			Root:        "appearance",
			Description: "UI look block {theme, terminal}; empty theme means system, empty terminal means dark",
			Get: func(c *Config) any {
				return Appearance{Theme: c.EffectiveTheme(), Terminal: c.EffectiveTerminalAppearance()}
			},
			Set: func(c *Config, raw json.RawMessage) error {
				var a Appearance
				if err := json.Unmarshal(raw, &a); err != nil {
					return fmt.Errorf("appearance must be an object {\"theme\": \"…\", \"terminal\": \"dark|follow\"}")
				}
				return ApplyAppearance(c, a)
			},
		},
		stringSetting("appearance.theme", "appearance",
			"UI theme: system, light, dark, or a lowercase palette id",
			func(c *Config) string { return c.EffectiveTheme() },
			nil,
			func(c *Config, s string) error {
				next := c.appearanceOrZero()
				next.Theme = s
				return ApplyAppearance(c, next)
			},
		),
		stringSetting("appearance.terminal", "appearance",
			"terminal dock appearance: dark (default — the dock paints the dark palette "+
				"under every app theme) or follow (the dock takes the app palette)",
			func(c *Config) string { return c.EffectiveTerminalAppearance() },
			nil,
			func(c *Config, s string) error {
				next := c.appearanceOrZero()
				next.Terminal = s
				return ApplyAppearance(c, next)
			},
		),
		{
			Path: "ui.tokens",
			Root: "ui",
			Description: "token overrides: colors {\"accent\": \"#7a4bd0\"} for every palette; " +
				"dimensions {\"spacing\": {\"row\": \"44px\"}, \"layout\": {\"sidebar\": \"280px\"}, " +
				"\"type\": {\"heading\": \"24px\"}} and fonts {\"mono-terminal\": \"Menlo, monospace\"} " +
				"apply to every palette — a set replaces the " +
				"whole object; to update one axis only, set ui.tokens.colors / ui.tokens.spacing / " +
				"ui.tokens.layout / ui.tokens.type / ui.tokens.fonts (key-wise merge); to update one token, set " +
				"ui.tokens.<axis>.<name> to a scalar (unparseable values and the " +
				"derived layout.docked-min refuse; locked tiers and contrast/range/relation " +
				"judgments warn and save; discover color " +
				"names with `gadak config get ui.tokens.catalog`, dimension names with " +
				"`gadak config get ui.tokens.dim-catalog`, font tokens: mono-terminal)",
			Get: func(c *Config) any {
				if c.UI == nil || c.UI.Tokens == nil {
					return UITokens{}
				}
				return *c.UI.Tokens
			},
			Set: func(c *Config, raw json.RawMessage) error {
				tokens, err := parseUITokens("ui.tokens", raw)
				if err != nil {
					return err
				}
				next := cloneUIConfig(c.UI)
				next.Tokens = tokens
				return ApplyUIConfig(c, next)
			},
		},
		uiTokenAxisSetting("colors"),
		uiTokenLeafTemplate("colors"),
		uiTokenAxisSetting("spacing"),
		uiTokenLeafTemplate("spacing"),
		uiTokenAxisSetting("layout"),
		uiTokenLeafTemplate("layout"),
		uiTokenAxisSetting("type"),
		uiTokenLeafTemplate("type"),
		uiTokenAxisSetting("fonts"),
		uiTokenLeafTemplate("fonts"),
		uiTokensByThemeSetting(),
		{
			Path: "ui.dataColors",
			Root: "ui",
			Description: "per-data inks: {\"label\": {\"urgent\": \"#c03030\"}, \"type\": {\"10007\": \"#d07020\"}, " +
				"\"status\": {\"inprogress\": \"#7e5904\"}} — type keys are issue type ids, status keys are " +
				"status categories (new|inprogress|done); display names are refused",
			Get: func(c *Config) any {
				out := map[string]map[string]string{}
				if c.UI != nil {
					for _, family := range uiDataFamilies {
						if len(c.UI.DataColors[family]) > 0 {
							out[family] = c.UI.DataColors[family]
						}
					}
				}
				return out
			},
			Set: func(c *Config, raw json.RawMessage) error {
				var in map[string]map[string]string
				if err := json.Unmarshal(raw, &in); err != nil {
					return fmt.Errorf("ui.dataColors must be an object of family→key→hex")
				}
				next := cloneUIConfig(c.UI)
				next.DataColors = in
				return ApplyUIConfig(c, next)
			},
		},
		refuseSetting("ui.tokens.catalog", "ui",
			"read-only color-token catalog (name, cssVar, tier, rules, per-palette values) — "+
				"the discovery path for ui.tokens keys",
			func(c *Config) any { return tokencheck.CatalogTokens() },
			"ui.tokens.catalog is read-only — it ships with the binary; set ui.tokens instead",
		),
		refuseSetting("ui.tokens.dim-catalog", "ui",
			"read-only dimension-token catalog (axis, name, cssVar, tier, default, range, "+
				"relations) — the discovery path for ui.tokens spacing/layout/type keys",
			func(c *Config) any { return dimCatalogEntries() },
			"ui.tokens.dim-catalog is read-only — it ships with the binary; set ui.tokens instead",
		),
		{
			Path: "terminal",
			Root: "terminal",
			Description: "terminal behavior block: {shell, workingDir, scrollback, cursorBlink, renderer}; " +
				"a set replaces the whole object — omitted fields return to their defaults " +
				"(empty shell = $SHELL else /bin/sh, empty workingDir = the workspace dir, " +
				"scrollback 0 = 5000, empty renderer = xterm). Style (font, size, line height) " +
				"lives in ui.tokens.type.terminal, not here",
			Get: func(c *Config) any { return c.EffectiveTerminal() },
			Set: func(c *Config, raw json.RawMessage) error {
				var t TerminalConfig
				if err := json.Unmarshal(raw, &t); err != nil {
					return fmt.Errorf(`terminal must be an object {"shell": "/bin/zsh", "workingDir": "/tmp", "scrollback": 5000, "cursorBlink": false}`)
				}
				// Loading forgives a name that nobody knows; a write must not.
				var named struct {
					Renderer string `json:"renderer"`
				}
				if err := json.Unmarshal(raw, &named); err != nil {
					return fmt.Errorf("terminal.renderer: %w", err)
				}
				if _, err := validateTerminalRenderer(named.Renderer); err != nil {
					return err
				}
				return applyTerminal(c, t)
			},
		},
		stringSetting("terminal.shell", "terminal",
			"absolute shell path for new terminal sessions (empty = $SHELL, else /bin/sh; "+
				"existence is not checked here — a missing shell fails at create, by name)",
			func(c *Config) string { return c.EffectiveTerminal().Shell },
			validateTerminalShell,
			func(c *Config, v string) error {
				next := c.terminalOrZero()
				next.Shell = v
				return applyTerminal(c, next)
			},
		),
		stringSetting("terminal.workingDir", "terminal",
			"absolute starting directory for new terminal sessions (empty = the workspace "+
				"dir; a directory missing at create time falls back to it with a log line)",
			func(c *Config) string { return c.EffectiveTerminal().WorkingDir },
			validateTerminalWorkingDir,
			func(c *Config, v string) error {
				next := c.terminalOrZero()
				next.WorkingDir = v
				return applyTerminal(c, next)
			},
		),
		intSetting("terminal.scrollback", "terminal",
			"scrollback lines a terminal pane keeps (0 = default 5000; 200–100000 when set)",
			func(c *Config) int { return c.EffectiveTerminal().Scrollback },
			func(c *Config, n int) error {
				v, err := validateTerminalScrollback(n)
				if err != nil {
					return err
				}
				next := c.terminalOrZero()
				next.Scrollback = v
				return applyTerminal(c, next)
			},
		),
		{
			Path:        "terminal.cursorBlink",
			Root:        "terminal",
			Description: "cursor blink in the terminal pane (default false)",
			Get:         func(c *Config) any { return c.EffectiveTerminal().CursorBlink },
			Set: func(c *Config, raw json.RawMessage) error {
				b, err := decodeBool(raw, "terminal.cursorBlink")
				if err != nil {
					return err
				}
				next := c.terminalOrZero()
				next.CursorBlink = b
				return applyTerminal(c, next)
			},
		},
		stringSetting("terminal.renderer", "terminal",
			"what draws the terminal pane: xterm (default) or yeoul (our own engine, "+
				"experimental); read when a pane opens",
			func(c *Config) string { return cmp.Or(string(c.EffectiveTerminal().Renderer), DefaultTerminalRenderer) },
			func(v string) (string, error) {
				r, err := validateTerminalRenderer(v)
				return string(r), err
			},
			func(c *Config, v string) error {
				next := c.terminalOrZero()
				next.Renderer = TerminalRenderer(v)
				return applyTerminal(c, next)
			},
		),
		intSetting("syncIntervalSec", "syncIntervalSec",
			"incremental sync period in seconds (0 = default 60; min 15 when set)",
			func(c *Config) int { return c.SyncIntervalSec },
			func(c *Config, n int) error {
				if err := ValidateIntervals(n, 0); err != nil {
					return err
				}
				if n < 0 {
					n = 0
				}
				c.SyncIntervalSec = n
				return nil
			},
		),
		intSetting("reconcileIntervalSec", "reconcileIntervalSec",
			"deletion-reconcile period in seconds (0 = default 3600; min 300 when set)",
			func(c *Config) int { return c.ReconcileIntervalSec },
			func(c *Config, n int) error {
				if err := ValidateIntervals(0, n); err != nil {
					return err
				}
				if n < 0 {
					n = 0
				}
				c.ReconcileIntervalSec = n
				return nil
			},
		),
		intSetting("sprintIntervalSec", "sprintIntervalSec",
			"how often boards and sprints are re-read when no fetched issue pointed at one, in seconds (0 = default 600; min 15 when set; at or under syncIntervalSec = every tick)",
			func(c *Config) int { return c.SprintIntervalSec },
			func(c *Config, n int) error {
				if err := validateInterval("sprintIntervalSec", n, MinSyncIntervalSec); err != nil {
					return err
				}
				if n < 0 {
					n = 0
				}
				c.SprintIntervalSec = n
				return nil
			},
		),
		intSetting("quietSpaceIntervalSec", "quietSpaceIntervalSec",
			"how often Confluence spaces with no change in the last week are asked, in seconds (0 = default 3600; min 15 when set; at or under syncIntervalSec = every space every tick)",
			func(c *Config) int { return c.QuietSpaceIntervalSec },
			func(c *Config, n int) error {
				if err := validateInterval("quietSpaceIntervalSec", n, MinSyncIntervalSec); err != nil {
					return err
				}
				if n < 0 {
					n = 0
				}
				c.QuietSpaceIntervalSec = n
				return nil
			},
		),
		intSetting("staleThresholdHours", "staleThresholdHours",
			"hours in the current status before an unresolved issue counts as stale (0 = client default 72)",
			func(c *Config) int { return c.StaleThresholdHours },
			func(c *Config, n int) error {
				if n < 0 {
					n = 0
				}
				c.StaleThresholdHours = n
				return nil
			},
		),
		stringSetting("retro.sessionGap", "retro",
			"the read-gap that splits person reads into sessions for gadak retro and the "+
				"retro endpoint: a Go duration, 5m to 24h (empty = 30m; the --session-gap flag and the "+
				"session_gap parameter override it per run)",
			func(c *Config) string { return c.EffectiveRetroSessionGap() },
			validateRetroSessionGap,
			func(c *Config, v string) error {
				if v == "" {
					c.Retro = nil
					return nil
				}
				c.Retro = &RetroConfig{SessionGap: v}
				return nil
			},
		),
		boolSetting("notify", "notify",
			"OS desktop notifications from the watch loop (default true)",
			func(c *Config) bool { return c.NotifyEnabled() },
			func(c *Config, b bool) {
				if b {
					c.Notify = nil
					return
				}
				f := false
				c.Notify = &f
			},
		),
		boolSetting("devStatus", "devStatus",
			"mirror Jira's internal development-status (dev-status) API into dev_links; "+
				"adds a per-issue request to each sync (default false)",
			func(c *Config) bool { return c != nil && c.DevStatus },
			func(c *Config, b bool) { c.DevStatus = b },
		),
		boolSetting("remoteLinks", "remoteLinks",
			"mirror a Jira site's remote issue links (web links, such as GitHub pull requests) into remote_links; "+
				"adds a per-issue request to each sync, and issues already mirrored fill in on `gadak sync --full` (default false)",
			func(c *Config) bool { return c != nil && c.RemoteLinks },
			func(c *Config, b bool) { c.RemoteLinks = b },
		),
		// The one machine-level resident (GDK-2070): stored in
		// machine-settings.json at the gadak home root, not in this
		// workspace's config.json, so it holds across workspaces. Read and
		// written through internal/config/machine.go; the per-workspace
		// Config the catalog passes is deliberately ignored.
		machineBoolSetting(SkillAutoInstallPath, "skill",
			"machine-wide (every workspace on this machine, not this config.json): "+
				"may init, pairing and install-cli install the Claude Code skill into "+
				"~/.claude/skills/gadak (default true). When false they never create or "+
				"refresh it and never ask; answering \"n\" at init's one-time prompt sets "+
				"this to false. GADAK_SKILL_AUTO=0 opts out for one process. "+
				"`gadak skill install` is the deliberate verb and always works",
			true, SetSkillAutoInstall),
		{
			Path: "actor",
			Root: "actor",
			Description: "workspace-default acting identity for writes to a built-in/paired origin " +
				"(GDK-586): {\"slug\", \"name\", \"kind\": agent|person}; a person block with no slug " +
				"derives one from the name (`gadak me set \"Your Name\"` writes it); env GADAK_ACTOR " +
				"wins over it and Claude Code is auto-detected when neither is set (never sent to a " +
				"connected Cloud site)",
			Get: func(c *Config) any {
				if c == nil || c.Actor == nil {
					return ActorConfig{}
				}
				return *c.Actor
			},
			Set: func(c *Config, raw json.RawMessage) error {
				// Object form {"slug","name","kind"}; the "slug|name"
				// shorthand (the GADAK_ACTOR shape) parses through the same
				// owner and stays an agent.
				var in ActorConfig
				if err := json.Unmarshal(raw, &in); err != nil {
					s, serr := decodeString(raw, "actor")
					if serr != nil {
						return fmt.Errorf("actor must be an object {\"slug\": \"claude:354bff2b\", \"name\": \"Claude Code\", \"kind\": \"agent|person\"} or the shorthand string \"slug|name\"")
					}
					in.Slug, in.Name = ParseActorShorthand(s)
				}
				v, err := ValidateActor(in.Slug, in.Name, in.Kind)
				if err != nil {
					return err
				}
				if v == nil {
					c.Actor = nil
					return nil
				}
				// The whole-block set replaces, but a trailer the same object
				// carried must survive it — dropping it here would silently
				// flip the attribution line back on. The shorthand form never
				// carries one.
				v.Trailer = in.Trailer
				c.Actor = v
				return nil
			},
		},
		{
			Path: "actor.trailer",
			Root: "actor",
			Description: "stamp agent-authored comments and new issues on a Jira or Linear origin with " +
				"\"— via gadak · <actor>\" (the built-in origin records the actor as the author instead; default true)",
			Get: func(c *Config) any { return c.ActorTrailerEnabled() },
			Set: func(c *Config, raw json.RawMessage) error {
				b, err := decodeBool(raw, "actor.trailer")
				if err != nil {
					return err
				}
				next := c.actorOrZero()
				if b {
					next.Trailer = nil
				} else {
					f := false
					next.Trailer = &f
				}
				// The block may exist for the switch alone (the actor itself can
				// come from GADAK_ACTOR or auto-detection); an all-zero result
				// stores nothing, same as every default-valued leaf here.
				if next == (ActorConfig{}) {
					c.Actor = nil
					return nil
				}
				c.Actor = &next
				return nil
			},
		},
		stringSetting("locale", "locale",
			"display-name language of a built-in workspace's origin: \"\", en, ko, ja, de "+
				"(empty = English). Status / issue-type / field names and agent aliases follow it; "+
				"priority names stay English, like a live Cloud site (GDK-597). Changing it rebuilds "+
				"the mirror on the next sync — display names are cached. A connected workspace "+
				"ignores it: its language is the Atlassian account's",
			func(c *Config) string { return c.Locale },
			validateLocale,
			func(c *Config, v string) error { c.Locale = v; return nil },
		),
		stringsSetting("serve.publicUrls", "serve",
			"http(s) origins whose DNS name this machine's serve answers (--public-url "+
				"shape, repeatable; the machine's own Tailscale MagicDNS name is detected at "+
				"serve start and needs no entry). Each name widens the rebinding guard for "+
				"that one Host only",
			func(c *Config) []string { return sliceOrEmpty(c.ServePublicURLs()) },
			ValidatePublicURLs,
			func(c *Config, v []string) error {
				if len(v) == 0 {
					c.Serve = nil
					return nil
				}
				c.Serve = &ServeConfig{PublicURLs: v}
				return nil
			},
		),
		boolSetting("frozen", "frozen",
			"freeze this workspace: no request leaves for the origin — pulls and "+
				"writes alike (demo / scrubbed-fixture latch, GDK-181/GDK-507); mirror reads still work",
			func(c *Config) bool { return c.SyncFrozen() },
			func(c *Config, b bool) { c.Frozen = b },
		),
		intSetting("attachmentCacheMB", "attachmentCacheMB",
			"on-disk attachment cache cap in megabytes (0 = package default 512)",
			func(c *Config) int { return c.AttachmentCacheMB },
			func(c *Config, n int) error {
				if n < 0 {
					n = 0
				}
				c.AttachmentCacheMB = n
				return nil
			},
		),
		intSetting("attachmentMaxMB", "attachmentMaxMB",
			"largest attachment in megabytes: the built-in origin's upload cap and the byte cache's per-file ceiling (0 = defaults, 1024 and 64; negative = no cap)",
			func(c *Config) int { return c.AttachmentMaxMB },
			func(c *Config, n int) error {
				// A negative value passes through as "no cap" — the origin
				// implements it, and clamping it to 0 here silently meant
				// the 1 GiB default instead, so the knob advertised a range
				// it could not reach (GDK-1617 review).
				c.AttachmentMaxMB = n
				return nil
			},
		),
		{
			Path:        "features",
			Root:        "features",
			Description: "optional-surface flags (feed, deploy, qa, teamGroups)",
			Get:         func(c *Config) any { return NormalizeFeatures(c.Features) },
			Set: func(c *Config, raw json.RawMessage) error {
				var m map[string]bool
				if err := json.Unmarshal(raw, &m); err != nil {
					return fmt.Errorf("features must be an object of bools")
				}
				c.Features = NormalizeFeatures(m)
				return nil
			},
		},
		featureLeaf("feed", "personal activity feed"),
		featureLeaf("deploy", "deploy column and filters"),
		featureLeaf("qa", "QA column, filters, and inline field edit"),
		featureLeaf("teamGroups", "team/group taxonomy surfaces"),
		stringsSetting("projects", "projects",
			"Jira project keys to mirror (empty = every project this account can see)",
			func(c *Config) []string { return sliceOrEmpty(c.Projects) },
			ValidateProjectKeys,
			func(c *Config, v []string) error { c.Projects = v; return nil },
		),
		stringSetting("defaultProject", "defaultProject",
			"project key used when create omits --project / project_key (empty = unset)",
			func(c *Config) string { return c.DefaultProject },
			ValidateDefaultProject,
			func(c *Config, v string) error { c.DefaultProject = v; return nil },
		),
		stringSetting("defaultIssueTypeId", "defaultIssueTypeId",
			"Jira issue type id used when create omits --type / issue_type (empty = unset; not a display name)",
			func(c *Config) string { return c.DefaultIssueTypeID },
			ValidateDefaultIssueTypeID,
			func(c *Config, v string) error { c.DefaultIssueTypeID = v; return nil },
		),
		stringSetting("defaultIssueType", "defaultIssueType",
			"optional display label for defaultIssueTypeId; create never resolves against this name",
			func(c *Config) string { return c.DefaultIssueType },
			validateDefaultIssueType,
			func(c *Config, v string) error { c.DefaultIssueType = v; return nil },
		),
		stringSetting("qaDashboardUrl", "qaDashboardUrl",
			"external QA dashboard origin for issue-to-test-run links",
			func(c *Config) string { return c.QaDashboardURL },
			nil,
			func(c *Config, s string) error { c.QaDashboardURL = s; return nil },
		),
		{
			Path:        "confluence",
			Root:        "confluence",
			Description: "wiki-page source: {enabled, spaces}; empty spaces = every team space (personal excluded); alias: wiki",
			Get:         getConfluence,
			Set:         setConfluence,
		},
		{
			Path:        "confluence.enabled",
			Root:        "confluence",
			Description: "wiki-page mirror on/off; alias: wiki.enabled",
			Get:         func(c *Config) any { return c.Confluence != nil },
			Set: func(c *Config, raw json.RawMessage) error {
				b, err := decodeBool(raw, "confluence.enabled")
				if err != nil {
					return err
				}
				var spaces []string
				if c.Confluence != nil {
					spaces = c.Confluence.Spaces
				}
				return ApplyConfluence(c, &b, spaces)
			},
		},
		stringsSetting("confluence.spaces", "confluence",
			"mirrored wiki space keys (rejected while the source is off); alias: wiki.spaces",
			func(c *Config) []string {
				if c.Confluence == nil {
					return []string{}
				}
				return sliceOrEmpty(c.Confluence.Spaces)
			},
			nil,
			func(c *Config, v []string) error { return ApplyConfluence(c, nil, v) },
		),
		stringSetting("memory.space", "memory",
			"space key the memory verbs own (empty = built-in's seeded space; connected refuses until set; the sync joins it into scope even outside confluence.spaces, so a full sync keeps its pages)",
			func(c *Config) string {
				if c.Memory == nil {
					return ""
				}
				return c.Memory.Space
			},
			validateMemorySpace,
			func(c *Config, v string) error {
				if v == "" {
					c.Memory = nil
					return nil
				}
				c.Memory = &MemoryConfig{Space: v}
				return nil
			},
		),
		typedSliceSetting("fields", "fields",
			"discovered/pinned custom-field specs (alias, ids, role, kind)",
			func(c *Config) []FieldSpec { return sliceOrEmpty(c.Fields) },
			func(c *Config, v []FieldSpec) error { c.Fields = v; return nil },
			"fields must be an array of field specs",
		),
		refuseSetting("fieldMap", "fieldMap",
			"legacy alias→custom-field id map; LoadFor synthesizes into fields and clears it (set refuses — use fields)",
			func(c *Config) any { return mapOrEmpty(c.FieldMap) },
			`use "fields" instead — fieldMap is a legacy shape that is migrated away on the next load`,
		),
		stringsSetting("bodyFields", "bodyFields",
			"ADF custom-field ids folded into full-text search",
			func(c *Config) []string { return sliceOrEmpty(c.BodyFields) },
			nil,
			func(c *Config, v []string) error { c.BodyFields = v; return nil },
		),
		refuseSetting("editableFields", "editableFields",
			"legacy alias→field id write allowlist; LoadFor overlays onto fields and clears it (set refuses — use fields)",
			func(c *Config) any { return mapOrEmpty(c.EditableFields) },
			`use "fields" instead — editableFields is a legacy shape that is migrated away on the next load`,
		),
		typedSliceSetting("members", "members",
			"static member directory (email, name, group, …)",
			func(c *Config) []Member { return sliceOrEmpty(c.Members) },
			func(c *Config, v []Member) error { c.Members = v; return nil },
			"members must be an array of member objects",
		),
		typedSliceSetting("groupRules", "groupRules",
			"first-match group classification rules",
			func(c *Config) []GroupRule { return sliceOrEmpty(c.GroupRules) },
			func(c *Config, v []GroupRule) error { c.GroupRules = v; return nil },
			"groupRules must be an array of rule objects",
		),
		stringSetting("groupQuery", "groupQuery",
			"optional SELECT/WITH (key, group) that classifies issues; empty string = fall through",
			func(c *Config) string { return c.GroupQuery },
			func(s string) (string, error) {
				v := strings.TrimSpace(s)
				if err := ValidateGroupQuery(v); err != nil {
					return "", err
				}
				return v, nil
			},
			func(c *Config, v string) error { c.GroupQuery = v; return nil },
		),
		stringMapSetting("groupLabels", "groupLabels",
			"group key → display label",
			func(c *Config) map[string]string { return mapOrEmpty(c.GroupLabels) },
			func(c *Config, v map[string]string) error { c.GroupLabels = v; return nil },
		),
		stringMapSetting("groupColors", "groupColors",
			"group key → hex color",
			func(c *Config) map[string]string { return mapOrEmpty(c.GroupColors) },
			func(c *Config, v map[string]string) error { c.GroupColors = v; return nil },
		),
		typedMapSetting("productByGroup", "productByGroup",
			"group key → {key, label} product bucket",
			func(c *Config) map[string]Product { return mapOrEmpty(c.ProductByGroup) },
			func(c *Config, v map[string]Product) error { c.ProductByGroup = v; return nil },
			"productByGroup must be an object of {key, label}",
		),
	}
	return out
}

func featureLeaf(name, desc string) Setting {
	path := "features." + name
	return Setting{
		Path:        path,
		Root:        "features",
		Description: desc,
		Get: func(c *Config) any {
			return NormalizeFeatures(c.Features)[name]
		},
		Set: func(c *Config, raw json.RawMessage) error {
			b, err := decodeBool(raw, path)
			if err != nil {
				return err
			}
			if c.Features == nil {
				c.Features = map[string]bool{}
			}
			c.Features[name] = b
			return nil
		},
	}
}

func intSetting(path, root, desc string, get func(*Config) int, set func(*Config, int) error) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			n, err := decodeInt(raw, path)
			if err != nil {
				return err
			}
			return set(c, n)
		},
	}
}

// boolSetting is a plain bool catalog entry. It carries no default of its
// own — the getter and setter closures own that.
func boolSetting(path, root, desc string, get func(*Config) bool, set func(*Config, bool)) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			b, err := decodeBool(raw, path)
			if err != nil {
				return err
			}
			set(c, b)
			return nil
		},
	}
}

// stringSetting is a plain string catalog entry: decode, validate, assign.
// validate may be nil (no rule beyond the wire type); the setter owns any
// richer assignment (a nested block, an apply pass) and returns its error,
// so a leaf that applies rather than stores keeps its refusal behavior.
func stringSetting(path, root, desc string, get func(*Config) string, validate func(string) (string, error), set func(*Config, string) error) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			s, err := decodeString(raw, path)
			if err != nil {
				return err
			}
			if validate != nil {
				if s, err = validate(s); err != nil {
					return err
				}
			}
			return set(c, s)
		},
	}
}

// stringsSetting is the []string sibling of stringSetting (projects,
// bodyFields, confluence.spaces); validate may be nil.
func stringsSetting(path, root, desc string, get func(*Config) []string, validate func([]string) ([]string, error), set func(*Config, []string) error) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			v, err := decodeStrings(raw, path)
			if err != nil {
				return err
			}
			if validate != nil {
				if v, err = validate(v); err != nil {
					return err
				}
			}
			return set(c, v)
		},
	}
}

// stringMapSetting is the map[string]string sibling (groupLabels,
// groupColors). No validator exists for these yet, so none is taken.
func stringMapSetting(path, root, desc string, get func(*Config) map[string]string, set func(*Config, map[string]string) error) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			v, err := decodeStringMap(raw, path)
			if err != nil {
				return err
			}
			return set(c, v)
		},
	}
}

// refuseSetting is a read-only leaf: Get shows what the migration or the
// binary owns, Set refuses with msg. The legacy-shape leaves (fieldMap,
// editableFields) and the token catalogs share it.
func refuseSetting(path, root, desc string, get func(*Config) any, msg string) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         get,
		Set: func(*Config, json.RawMessage) error {
			return fmt.Errorf("%s", msg)
		},
	}
}

// ── ui.tokens.<axis> subpaths and ui.tokens.<axis>.<name> leaves (GDK-853) ──

// uiTokenAxisExamples is the example body each axis subpath's description
// teaches. Every value is one a real set accepts alone (body "14px" is not:
// the type-step relation holds title at its default 15px, which is < 14+2).
var uiTokenAxisExamples = map[string]string{
	"colors":  `{"accent": "#7a4bd0"}`,
	"spacing": `{"row": "44px"}`,
	"layout":  `{"sidebar": "280px"}`,
	"type":    `{"heading": "24px"}`,
	"fonts":   `{"mono-terminal": "Menlo, monospace"}`,
}

// uiTokenAxisSetting builds one ui.tokens.<axis> entry. The whole-object
// ui.tokens set replaces — an agent that stores colors and then sets
// spacing used to drop colors on the second write (the GDK-853 friction).
// The subpath merges key-wise instead: named keys update, everything else
// (other keys of the axis, other axes, tokensByTheme, dataColors) survives,
// a null value deletes its key, and {} (or null) is a no-op. Validation
// still judges the merged whole through ApplyUIConfig, so a refused write
// leaves the config untouched exactly like every other set.
func uiTokenAxisSetting(axis string) Setting {
	path := "ui.tokens." + axis
	discovery := uiTokenDiscovery(axis)
	rules := uiTokenRules(axis)
	return Setting{
		Path: path,
		Root: "ui",
		Description: fmt.Sprintf("the %s axis of ui.tokens as a key-wise merge: %s updates the named "+
			"keys only — other keys, the other axes and ui.tokensByTheme are preserved; "+
			"a null value deletes its key, {} is a no-op; one token: ui.tokens.%s.<name> with a scalar "+
			"(token names: %s; %s)",
			axis, uiTokenAxisExamples[axis], axis, discovery, rules),
		Get: func(c *Config) any {
			return mapOrEmpty(uiTokenAxisMap(uiTokensOf(c), axis))
		},
		Set: func(c *Config, raw json.RawMessage) error {
			patch, err := parseUITokenAxisPatch(path, raw)
			if err != nil {
				return err
			}
			if len(patch) == 0 {
				return nil // {} (and null): merge nothing, touch nothing
			}
			next := cloneUIConfig(c.UI)
			next.Tokens = mergeUITokenAxis(uiTokensOf(c), axis, patch)
			return ApplyUIConfig(c, next)
		},
	}
}

// uiTokensByThemeSetting hoists the ui.tokensByTheme entry out of
// buildSettings' literal list. Its two closures carry the overlay parse
// loop and the nil-deref-guarded Get, and gocyclo bills nested-closure
// branches to the enclosing function — the inline copy is a large share of
// buildSettings' complexity (GDK-1922). Shape is byte-identical to the
// literal it replaces.
func uiTokensByThemeSetting() Setting {
	return Setting{
		Path: "ui.tokensByTheme",
		Root: "ui",
		Description: "per-palette token overlays: {\"dark\": {\"accent\": \"#9a6be0\"}} — " +
			"each named palette is validated against that palette's rules",
		Get: func(c *Config) any {
			out := map[string]UITokens{}
			if c.UI != nil {
				for p, t := range c.UI.TokensByTheme {
					if t != nil {
						out[p] = *t
					}
				}
			}
			return out
		},
		Set: func(c *Config, raw json.RawMessage) error {
			var in map[string]json.RawMessage
			if err := json.Unmarshal(raw, &in); err != nil {
				return fmt.Errorf("ui.tokensByTheme must be an object of palette→token map")
			}
			byTheme := map[string]*UITokens{}
			palettes := slices.Sorted(maps.Keys(in))
			for _, p := range palettes {
				t, err := parseThemeTokenOverlay("ui.tokensByTheme."+p, in[p])
				if err != nil {
					return err
				}
				byTheme[p] = t
			}
			next := cloneUIConfig(c.UI)
			next.TokensByTheme = byTheme
			return ApplyUIConfig(c, next)
		},
	}
}

// typedSliceSetting is the []T sibling of stringSetting (fields, members,
// groupRules): each of the three spelled its own RawMessage→[]T decode with
// its own refusal sentence, and those sentences are CLI contract — notArray
// carries them verbatim so the fold cannot change a letter (GDK-1922).
func typedSliceSetting[T any](path, root, desc string, get func(*Config) []T, set func(*Config, []T) error, notArray string) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			var v []T
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("%s", notArray)
			}
			return set(c, v)
		},
	}
}

// typedMapSetting is the map[string]T sibling of typedSliceSetting
// (productByGroup is its first resident): the last family-shaped item was
// a hand-written RawMessage→map decode, and its refusal sentence is CLI
// contract — notObject carries it verbatim so the fold cannot change a
// letter (GDK-1922).
func typedMapSetting[T any](path, root, desc string, get func(*Config) map[string]T, set func(*Config, map[string]T) error, notObject string) Setting {
	return Setting{
		Path:        path,
		Root:        root,
		Description: desc,
		Get:         func(c *Config) any { return get(c) },
		Set: func(c *Config, raw json.RawMessage) error {
			var v map[string]T
			if err := json.Unmarshal(raw, &v); err != nil {
				return fmt.Errorf("%s", notObject)
			}
			return set(c, v)
		},
	}
}

// uiTokensOf reads the token block nil-safely (a catalog Get runs on configs
// that have no ui block at all).
func uiTokensOf(c *Config) *UITokens {
	if c == nil || c.UI == nil {
		return nil
	}
	return c.UI.Tokens
}

// uiTokenAxisMap reads one axis off a UITokens; nil-safe like the Get that
// calls it.
func uiTokenAxisMap(t *UITokens, axis string) map[string]string {
	if t == nil {
		return nil
	}
	switch axis {
	case "colors":
		return t.Colors
	case "spacing":
		return t.Spacing
	case "layout":
		return t.Layout
	case "fonts":
		return t.Fonts
	default: // "type"
		return t.Type
	}
}

// parseUITokenAxisPatch decodes one axis-set body: token name → value, where
// a JSON null deletes that key. Values must be strings (or null) — an object
// under a key means the caller sent the ui.tokens wrapper shape to a
// one-axis path.
func parseUITokenAxisPatch(path string, raw json.RawMessage) (map[string]*string, error) {
	var in map[string]*string
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object of token→value with string values (null deletes the key) — the {\"colors\": …} wrapper shape is ui.tokens itself", path)
	}
	return in, nil
}

// mergeUITokenAxis stages the post-merge token block: cur copied, one axis
// rebuilt from a fresh map with the patch applied. Only the patched axis is
// rebuilt — a refused write must leave every live map untouched (the
// cloneUIConfig guarantee), so the other axes ride as shared read-only maps
// exactly like the parsed replacements the whole-object setters install.
// Deleting the last token anywhere clears the block, matching what
// `ui.tokens null` does.
func mergeUITokenAxis(cur *UITokens, axis string, patch map[string]*string) *UITokens {
	next := &UITokens{}
	if cur != nil {
		*next = *cur
	}
	merged := map[string]string{}
	for k, v := range uiTokenAxisMap(next, axis) {
		merged[k] = v
	}
	for k, v := range patch {
		if v == nil {
			delete(merged, k)
			continue
		}
		merged[k] = *v
	}
	if len(merged) == 0 {
		merged = nil
	}
	switch axis {
	case "colors":
		next.Colors = merged
	case "spacing":
		next.Spacing = merged
	case "layout":
		next.Layout = merged
	case "fonts":
		next.Fonts = merged
	default:
		next.Type = merged
	}
	if len(next.Colors)+len(next.Spacing)+len(next.Layout)+len(next.Type)+len(next.Fonts) == 0 {
		return nil
	}
	return next
}

// uiTokenAxisNames is the closed set of ui.tokens.<axis> keys. Leaf paths
// ui.tokens.<axis>.<name> resolve against this list so the catalog listing
// stays one template row per axis instead of one row per token (GDK-853).
var uiTokenAxisNames = []string{"colors", "spacing", "layout", "type", "fonts"}

// uiTokenLeafExamples is the scalar body each axis leaf template teaches.
// Values are ones a real set accepts alone (same source as uiTokenAxisExamples,
// plus type.terminal — the GDK-853 motivating path, independent of the type ladder).
var uiTokenLeafExamples = map[string]struct{ name, value string }{
	"colors":  {"accent", "#7a4bd0"},
	"spacing": {"row", "44px"},
	"layout":  {"sidebar", "280px"},
	"type":    {"terminal", "15px"},
	"fonts":   {"mono-terminal", "Menlo, monospace"},
}

func uiTokenLeafTemplate(axis string) Setting {
	return uiTokenLeafSetting(axis, "<name>")
}

// parseUITokenLeafPath splits ui.tokens.<axis>.<name>. Exact catalog paths
// (ui.tokens.type, ui.tokens.catalog) do not match: they have no name segment.
func parseUITokenLeafPath(path string) (axis, name string, ok bool) {
	const prefix = "ui.tokens."
	if !strings.HasPrefix(path, prefix) {
		return "", "", false
	}
	rest := path[len(prefix):]
	for _, ax := range uiTokenAxisNames {
		p := ax + "."
		if strings.HasPrefix(rest, p) {
			name = rest[len(p):]
			if name == "" {
				return "", "", false
			}
			return ax, name, true
		}
	}
	return "", "", false
}

func uiTokenDiscovery(axis string) string {
	if axis == "colors" {
		return "`gadak config get ui.tokens.catalog`"
	}
	if axis == "fonts" {
		// Named inline, not as a command: the other two axes point at real
		// catalogs, but `config get ui.tokens.fonts` returns the stored
		// overrides ({} when unset), so pointing there under the words
		// "token names" promised a listing that command does not give
		// (GDK-769 audit). One token fits in the sentence.
		return "mono-terminal, the terminal pane stack — the only token on this axis"
	}
	return "`gadak config get ui.tokens.dim-catalog`"
}

func uiTokenRules(axis string) string {
	if axis == "colors" {
		return "unparseable values refuse; locked tiers and contrast/ΔEok judgments warn and save"
	}
	if axis == "fonts" {
		return "values that do not parse as a font stack refuse — comma-separated families (1-8, at most 256 characters total), each a bare identifier (Menlo) or a quoted name ('JetBrains Mono'); no warn tier exists"
	}
	return "unparseable lengths and the derived docked-min refuse; range and relation judgments warn and save"
}

// knownUITokenName reports the catalog's bare name for a leaf segment.
// Bare names ("terminal", "accent") and CSS-variable spellings
// ("--text-terminal", "--color-accent") both resolve; the stored key is the
// bare name so a leaf set matches an axis JSON set of the same token.
func knownUITokenName(axis, name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", false
	}
	if axis == "colors" {
		if _, ok := tokencheck.TierOf(name); !ok {
			return "", false
		}
		return strings.TrimPrefix(name, "--color-"), true
	}
	if axis == "fonts" {
		bare, _, ok := uiFontToken(name)
		return bare, ok
	}
	want, ok := tokencheck.DimTokenOf(axis, name)
	if !ok {
		return "", false
	}
	for _, n := range dimDiscoveryNames()[axis] {
		tok, _ := tokencheck.DimTokenOf(axis, n)
		if n == name || tok.CSSVar == want.CSSVar {
			return n, true
		}
	}
	return "", false
}

// uiTokenLeafSetting is one ui.tokens.<axis>.<name> entry. The axis subpath
// merges a JSON object; this merges a single scalar the same way
// `gadak config set locale ko` does — no quotes, no one-key wrapper.
// Validation still judges the merged whole through ApplyUIConfig.
func uiTokenLeafSetting(axis, name string) Setting {
	path := "ui.tokens." + axis + "." + name
	ex := uiTokenLeafExamples[axis]
	discovery := uiTokenDiscovery(axis)
	rules := uiTokenRules(axis)
	return Setting{
		Path: path,
		Root: "ui",
		Description: fmt.Sprintf("one %s token as a scalar: ui.tokens.%s.%s %s merges that key — "+
			"other keys, the other axes and ui.tokensByTheme are preserved; "+
			"null deletes it (token names: %s; %s)",
			axis, axis, ex.name, ex.value, discovery, rules),
		Get: func(c *Config) any {
			// A known name resolves to its catalog key; an unknown one reads
			// under the name as given, the same key its own set stored. Both
			// the ui.tokens object and the ui.tokens.<axis> merge already work
			// this way (GDK-913).
			key := name
			if canonical, ok := knownUITokenName(axis, name); ok {
				key = canonical
			}
			m := uiTokenAxisMap(uiTokensOf(c), axis)
			if v, ok := m[key]; ok {
				return v
			}
			return nil
		},
		Set: func(c *Config, raw json.RawMessage) error {
			// The name is not a second gate. ui.tokens (whole object) and
			// ui.tokens.<axis> (merge) both warn-and-save an unknown token
			// name — ApplyUIConfig / ValidateUIConfig documents that as
			// forward-compat, not an error (GDK-769). This leaf path once
			// rejected it (GDK-853, for discoverability), so the same token
			// set as a scalar and set as a JSON blob reached different
			// products. Route through the one gate the other two use: a known
			// name resolves to its catalog key, an unknown one passes through
			// as given and ApplyUIConfig carries the discovery hint as a
			// warning (GDK-913).
			key := name
			if canonical, ok := knownUITokenName(axis, name); ok {
				key = canonical
			}
			var patch map[string]*string
			if string(raw) == "null" {
				patch = map[string]*string{key: nil}
			} else {
				s, err := decodeString(raw, path)
				if err != nil {
					return err
				}
				patch = map[string]*string{key: &s}
			}
			next := cloneUIConfig(c.UI)
			next.Tokens = mergeUITokenAxis(uiTokensOf(c), axis, patch)
			return ApplyUIConfig(c, next)
		},
	}
}

type confluenceValue struct {
	Enabled *bool    `json:"enabled,omitempty"`
	Spaces  []string `json:"spaces,omitempty"`
}

func getConfluence(c *Config) any {
	if c.Confluence == nil {
		return map[string]any{"enabled": false, "spaces": []string{}}
	}
	return map[string]any{"enabled": true, "spaces": sliceOrEmpty(c.Confluence.Spaces)}
}

func setConfluence(c *Config, raw json.RawMessage) error {
	var in confluenceValue
	if err := json.Unmarshal(raw, &in); err != nil {
		return fmt.Errorf("confluence must be an object {\"enabled\": bool, \"spaces\": […]}")
	}
	return ApplyConfluence(c, in.Enabled, in.Spaces)
}

func decodeString(raw json.RawMessage, path string) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", fmt.Errorf("%s must be a string", path)
	}
	return s, nil
}

func decodeBool(raw json.RawMessage, path string) (bool, error) {
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false, fmt.Errorf("%s must be true or false", path)
	}
	return b, nil
}

func decodeInt(raw json.RawMessage, path string) (int, error) {
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return 0, fmt.Errorf("%s must be a number", path)
	}
	return n, nil
}

func decodeStrings(raw json.RawMessage, path string) ([]string, error) {
	var v []string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s must be a JSON array of strings", path)
	}
	if v == nil {
		return []string{}, nil
	}
	return v, nil
}

func decodeStringMap(raw json.RawMessage, path string) (map[string]string, error) {
	var v map[string]string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%s must be a JSON object of strings", path)
	}
	return v, nil
}

// sliceOrEmpty and mapOrEmpty are the GET-side nil→empty pair: a setting the
// user never configured must marshal as [] / {}, not null.
func sliceOrEmpty[T any](v []T) []T {
	if v == nil {
		return []T{}
	}
	return v
}

func mapOrEmpty[K comparable, V any](v map[K]V) map[K]V {
	if v == nil {
		return map[K]V{}
	}
	return v
}

// ── ui.tokens.dim-catalog (read-only dimension-token discovery, GDK-852) ──

// tokencheck owns the dimension catalog but exports lookup (DimAxes,
// DimTokenOf), not enumeration — and the discovery path must list every
// name without a second hand-maintained table. The same generated file
// tokencheck embeds is embedded here once more and parsed for the name
// list only: every field served to the user comes from tokencheck, and
// settings_dimcatalog_test.go pins the two reads of the one file together
// (it reads it off disk, so an embed/parse drift fails the test build).
//
//go:embed tokencheck/dim-catalog.json
var dimDiscoveryNamesJSON []byte

// dimDiscoveryNames parses the embedded file into axis → sorted token
// names. A parse failure is a build defect (the file is generated and
// committed); the zero result lists nothing, which the enumeration test
// fails loudly — the same stance as tokencheck's own embed.
func dimDiscoveryNames() map[string][]string {
	var file struct {
		Axes []struct {
			ID     string              `json:"id"`
			Tokens map[string]struct{} `json:"tokens"`
		} `json:"axes"`
	}
	out := map[string][]string{}
	if err := json.Unmarshal(dimDiscoveryNamesJSON, &file); err != nil {
		return out
	}
	for _, ax := range file.Axes {
		out[ax.ID] = slices.Sorted(maps.Keys(ax.Tokens))
	}
	return out
}

// dimCatalogEntry is one row of the read-only dimension-token discovery
// catalog — the sibling of tokencheck.CatalogToken on the color side.
// Min/Max read null where a relation owns the bound (row-excerpt,
// detail-max) or the token is locked, mirroring the embedded DimToken;
// Relations is always present, [] when the token stands alone, like the
// color catalog's rules field. Locked tokens (docked-min) stay in the
// same list, tier-marked — the color catalog's locked notation.
type dimCatalogEntry struct {
	Axis      string   `json:"axis"`
	Name      string   `json:"name"`
	CSSVar    string   `json:"cssVar"`
	Tier      string   `json:"tier"`
	Unit      string   `json:"unit"`
	Default   string   `json:"default"`
	Min       *float64 `json:"min"`
	Max       *float64 `json:"max"`
	Relations []string `json:"relations"`
}

// dimRelationSpec mirrors tokencheck's unexported dimRelations so the
// discovery output can state each cross-token rule as a sentence — the
// prose lives here because tokencheck never exports it. The sync is
// behavioral, not textual: TestDimCatalogRelationsMatchValidation fires
// every rule valid input can violate against ValidateDimensions, so the
// two tables cannot drift apart silently (overlay-max ≤ shell-max is
// pinned here but structurally unfirable — its ranges never overlap).
var dimRelationSpecs = []struct {
	axis    string
	a, b    string
	kind    string // "le" | "ge" | "ge_add"
	add     float64
	because string
}{
	{"spacing", "control-sm", "control", "le", 0, "the small control rides inside the regular one"},
	{"spacing", "row-excerpt", "row", "ge_add", 8, "a row carrying a preview line needs headroom"},
	{"layout", "detail-max", "detail-min", "ge", 0, "the docked panel cannot be narrower than its floor"},
	{"layout", "overlay-max", "shell-max", "le", 0, "the overlay panel cannot outgrow the shell"},
	{"layout", "sidebar-narrow", "sidebar", "le", 0, "the narrow sidebar step must not exceed the default"},
	{"type", "body", "micro", "ge_add", 2, "type steps closer than 2px read as noise, not hierarchy"},
	{"type", "title", "body", "ge_add", 2, "type steps closer than 2px read as noise, not hierarchy"},
	{"type", "heading", "title", "ge_add", 2, "type steps closer than 2px read as noise, not hierarchy"},
}

// dimRelationSentence renders one rule the way a write-time warning would
// state it, so the discovery output and the warning read the same.
func dimRelationSentence(axis, a, b, kind string, add float64, because string) string {
	tokA, _ := tokencheck.DimTokenOf(axis, a)
	tokB, _ := tokencheck.DimTokenOf(axis, b)
	switch kind {
	case "le":
		return fmt.Sprintf("%s must stay ≤ %s (%s)", tokA.CSSVar, tokB.CSSVar, because)
	case "ge_add":
		return fmt.Sprintf("%s must be ≥ %s + %s (%s)", tokA.CSSVar, tokB.CSSVar, dimNumber(tokB.Unit, add), because)
	default: // "ge"
		return fmt.Sprintf("%s must be ≥ %s (%s)", tokA.CSSVar, tokB.CSSVar, because)
	}
}

// dimNumber renders a bound in the token's unit (line-heights are unitless).
func dimNumber(unit string, v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if unit == "none" {
		return s
	}
	return s + "px"
}

// dimCatalogEntries builds the discovery output: axes in DimAxes() order,
// names sorted within an axis, every field from tokencheck.DimTokenOf —
// the embedded name list contributes names only. Each relation sentence
// rides on both participants: overriding either side can break the pair.
func dimCatalogEntries() []dimCatalogEntry {
	relations := map[string][]string{}
	for _, r := range dimRelationSpecs {
		s := dimRelationSentence(r.axis, r.a, r.b, r.kind, r.add, r.because)
		relations[r.axis+"\x00"+r.a] = append(relations[r.axis+"\x00"+r.a], s)
		relations[r.axis+"\x00"+r.b] = append(relations[r.axis+"\x00"+r.b], s)
	}
	names := dimDiscoveryNames()
	out := []dimCatalogEntry{}
	for _, axis := range tokencheck.DimAxes() {
		for _, name := range names[axis] {
			tok, ok := tokencheck.DimTokenOf(axis, name)
			if !ok {
				// Same file, same build; the enumeration test fails
				// loudly long before this could read as a short list.
				continue
			}
			rel := relations[axis+"\x00"+name]
			if rel == nil {
				rel = []string{}
			}
			out = append(out, dimCatalogEntry{
				Axis:      axis,
				Name:      name,
				CSSVar:    tok.CSSVar,
				Tier:      tok.Tier,
				Unit:      tok.Unit,
				Default:   tok.Default,
				Min:       tok.Min,
				Max:       tok.Max,
				Relations: rel,
			})
		}
	}
	return out
}
