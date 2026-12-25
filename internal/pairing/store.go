// Package pairing owns the device tokens that gate a serve's origin
// passthrough once it is exposed beyond loopback (GDK-433), and — since
// GDK-797/GDK-883 — its mirror REST for a client that is not a page of it.
//
// Model: each paired device — a remote gadak binding this serve as its
// workspace origin, or a script reading this serve's mirror — gets an
// opaque random token, presented as `Authorization: Bearer <token>` (the
// Jira DC PAT shape; the Cloud email:token Basic shape is deliberately
// not reused). The server stores only the SHA-256 hash plus metadata, in
// `pairing.json` inside the profile directory: next to config.json and
// its 0600 atomic-write convention, and never inside the mirror
// (gadak.db is a disposable cache of the origin, not a place for
// originals) or any export. The plaintext exists once, in `gadak pairing
// mint` output, inside a one-line offer.
//
// Gate semantics: while at least one active — unrevoked, unexpired —
// token exists, every request under origin.RESTPrefix must present a
// valid Bearer token whose scope admits the passthrough (ScopeOrigin or
// the home machine's ScopeLocalRouting), and a DNS-named Host inside the
// server's mirror REST must present a ScopeServe one. With no active
// token both surfaces behave exactly as before (implicit loopback trust,
// decision 0003; DNS Hosts stay behind the rebinding guard). There is no
// loopback bypass on the passthrough: a tailnet proxy reaches the serve
// as loopback, so the token is the only identity the server can
// distinguish.
package pairing

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/midagedev/gadak/internal/atomicfile"
	"github.com/midagedev/gadak/internal/filelock"
)

// ScopeOrigin is full origin passthrough — the device-token scope.
// It exists in the stored metadata so a narrower scope (read-only,
// wiki-only, local-routing) can be told apart from tokens minted before
// scopes mattered.
const ScopeOrigin = "origin"

// ScopeServe is the paired-client scope (GDK-797, widened by GDK-883): the
// whole mirror REST on this serve — everything the loopback web UI can
// call — and nothing outside it. It deliberately cannot
// ride the origin passthrough: a leaked serve token must not reach raw
// issuetap/Jira REST, and a minted origin token must not dump the
// mirror. The scopes are one-way doors by construction, not by caller
// discipline.
const ScopeServe = "serve"

// ScopeTerminal is the shell scope (GDK-863): the PTY sessions
// `gadak serve` runs, and nothing else. It is the third one-way door and
// the sharpest one — a leaked serve token leaks the data in the mirror, a
// leaked terminal token leaks the machine. So no other scope opens it and
// it opens no other surface: not the mirror REST, not the origin
// passthrough. It is never a default, and `pairing mint` will not produce
// one without --scope terminal being typed.
const ScopeTerminal = "terminal"

// ScopeLocalRouting is the home machine's own routing token. pairing list
// uses this so the `_home` row is not mistaken for a paired device.
const ScopeLocalRouting = "local-routing"

// HomeLabel is the reserved label of the home routing token. It is not a
// device: revoking it locks local writes while a serve is running.
const HomeLabel = "_home"

// StoreRel is the profile-relative path of the token store. A separate
// file, not a config.json key: config.json is settings the UI edits and
// exports surface; this is a credential-adjacent secret list.
const StoreRel = "pairing.json"

// tokenBytes is the entropy of a minted token: 32 random bytes, base64url
// (43 characters). Opaque — no structure for a remote party to parse.
const tokenBytes = 32

// StorePath is the absolute token-store path inside a profile directory.
func StorePath(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, StoreRel)
}

// Meta is one stored token. Hash is the hex SHA-256 of the plaintext; the
// plaintext is never persisted anywhere.
type Meta struct {
	Label      string     `json:"label"`
	Scope      string     `json:"scope"`
	Hash       string     `json:"hash"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

// Active reports whether this token admits requests at now. The home
// origin's clock is authoritative (GDK-369): expiry is judged where the
// store lives, never by a client-supplied timestamp.
func (m Meta) Active(now time.Time) bool {
	return m.RevokedAt == nil && !now.After(m.ExpiresAt)
}

type storeDoc struct {
	Tokens []Meta `json:"tokens"`
}

// Verdict is Authorize's answer.
type Verdict int

const (
	// VerdictOff: no active token exists, so the gate does not apply and
	// the passthrough keeps its pre-pairing behavior.
	VerdictOff Verdict = iota
	// VerdictAccept: a valid Bearer token was presented.
	VerdictAccept
	// VerdictReject: active tokens exist but the request carried no valid
	// one. Missing and wrong are the same answer — do not reveal which.
	VerdictReject
)

// Reason is why a rejected bearer was refused. Only tokens that were
// minted (hash in the store) get a detailed reason; anything else is
// unknown so a probe cannot tell unused strings from never-issued ones.
type Reason string

const (
	ReasonExpired Reason = "expired"
	ReasonRevoked Reason = "revoked"
	ReasonUnknown Reason = "unknown"
)

// Mint creates an origin-scope device token (a paired laptop riding the
// passthrough). Production mints name their scope via MintScoped (pairflow's
// mint command is the caller); this origin-scope surface carries no
// production call site — the tests state the token contract through it.
// ErrLabelExists is the duplicate-label refusal: a mint found an active
// token already carrying the label it was asked for, and refused before
// writing anything. Callers classify on it — the desktop's Devices tab
// answers 409 (GDK-2008) — so the classification no longer rides on this
// package's wording.
var ErrLabelExists = errors.New("pairing: label already in use")

// labelInUse is that refusal with the sentence it has always had. It
// carries the sentinel through Is rather than through %w on purpose: %w
// would print the sentinel's own text in front of the sentence, and this
// sentence is what a device-pairing form shows a person.
type labelInUse struct{ msg string }

func (e *labelInUse) Error() string        { return e.msg }
func (e *labelInUse) Is(target error) bool { return target == ErrLabelExists }

func Mint(dir, label string, ttl time.Duration, now time.Time) (string, Meta, error) {
	return MintScoped(dir, label, ScopeOrigin, ttl, now)
}

// MintScoped is Mint with the scope named. scope is ScopeOrigin or
// ScopeServe; anything else is refused — minting a token whose scope no
// gate reads would be a silent lie. The reserved `_home` label keeps its
// ScopeLocalRouting regardless, so a stray `--label _home --scope serve`
// cannot manufacture a mirror-reading routing token.
func MintScoped(dir, label, scope string, ttl time.Duration, now time.Time) (string, Meta, error) {
	token, meta, err := prepareMint(label, scope, ttl, now)
	if err != nil {
		return "", Meta{}, err
	}
	err = mutateStore(dir, func(doc *storeDoc) error {
		for _, m := range doc.Tokens {
			if m.Label == meta.Label && m.Active(now) {
				return &labelInUse{msg: fmt.Sprintf("pairing: an active token labeled %q already exists; revoke it first or pick another label", meta.Label)}
			}
		}
		doc.Tokens = append(doc.Tokens, meta)
		return nil
	})
	if err != nil {
		return "", Meta{}, err
	}
	return token, meta, nil
}

// MintScopedMulti mints one token per scope under one label in a single
// store write — GDK-1498's offer-v2 shape, where a device is one label
// carrying several scoped credentials. scopes must be non-empty and
// duplicate-free, and the label-conflict check runs against tokens
// already in the store, not the siblings being minted — the whole device
// commits or nothing does, so a crash cannot strand half a phone.
func MintScopedMulti(dir, label string, scopes []string, ttl time.Duration, now time.Time) ([]string, []Meta, error) {
	if len(scopes) == 0 {
		return nil, nil, errors.New("pairing: mint needs at least one scope")
	}
	seen := make(map[string]bool, len(scopes))
	for _, scope := range scopes {
		if seen[scope] {
			return nil, nil, fmt.Errorf("pairing: scope %q listed twice in one mint", scope)
		}
		seen[scope] = true
	}
	tokens := make([]string, len(scopes))
	metas := make([]Meta, len(scopes))
	for i, scope := range scopes {
		tok, meta, err := prepareMint(label, scope, ttl, now)
		if err != nil {
			return nil, nil, err
		}
		tokens[i], metas[i] = tok, meta
	}
	err := mutateStore(dir, func(doc *storeDoc) error {
		for _, m := range doc.Tokens {
			if m.Label == metas[0].Label && m.Active(now) {
				return &labelInUse{msg: fmt.Sprintf("pairing: an active token labeled %q already exists; revoke it first or pick another label", metas[0].Label)}
			}
		}
		doc.Tokens = append(doc.Tokens, metas...)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return tokens, metas, nil
}

// Rotate replaces every live token with label by a newly minted one in a
// single store write, so pairing list never shows two live rows with the
// same name. Used for the home routing token: mint + revoke of the previous
// `_home` must not be two verbs a crash can split.
func Rotate(dir, label string, ttl time.Duration, now time.Time) (string, Meta, error) {
	// ScopeOrigin here is inert — Rotate's only caller is the `_home`
	// label, and scopeForLabel forces ScopeLocalRouting for it.
	token, meta, err := prepareMint(label, ScopeOrigin, ttl, now)
	if err != nil {
		return "", Meta{}, err
	}
	err = mutateStore(dir, func(doc *storeDoc) error {
		t := now.UTC()
		for i := range doc.Tokens {
			if doc.Tokens[i].Label == meta.Label && doc.Tokens[i].RevokedAt == nil {
				doc.Tokens[i].RevokedAt = &t
			}
		}
		doc.Tokens = append(doc.Tokens, meta)
		return nil
	})
	if err != nil {
		return "", Meta{}, err
	}
	return token, meta, nil
}

func prepareMint(label, scope string, ttl time.Duration, now time.Time) (string, Meta, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return "", Meta{}, errors.New("pairing: label is required")
	}
	if len(label) > 64 {
		return "", Meta{}, errors.New("pairing: label is longer than 64 characters")
	}
	switch scope {
	case "", ScopeOrigin:
		scope = ScopeOrigin
	case ScopeServe, ScopeTerminal:
	default:
		return "", Meta{}, fmt.Errorf("pairing: unknown scope %q (want %s, %s, or %s)", scope, ScopeOrigin, ScopeServe, ScopeTerminal)
	}
	if ttl <= 0 {
		return "", Meta{}, errors.New("pairing: ttl must be positive")
	}
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", Meta{}, fmt.Errorf("pairing: mint: %w", err)
	}
	token := encodeToken(raw)
	meta := Meta{
		Label:     label,
		Scope:     scopeForLabel(label, scope),
		Hash:      hashToken(token),
		CreatedAt: now.UTC(),
		ExpiresAt: now.UTC().Add(ttl),
	}
	return token, meta, nil
}

func scopeForLabel(label, scope string) string {
	if label == HomeLabel {
		return ScopeLocalRouting
	}
	return scope
}

// List returns every stored token, earliest created first, including
// revoked and expired ones — revocation is audit history, not noise.
func List(dir string) ([]Meta, error) {
	doc, err := readStore(dir)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, nil
	}
	out := append([]Meta(nil), doc.Tokens...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// Revoke revokes the token(s) selected by exact label or hash prefix and
// returns them. A device is one label (GDK-1498: one offer carries its
// every scope), so an exact label revokes every live token with that
// label; a hash prefix still selects exactly one and refuses
// ambiguities. Refuses an already-revoked token rather than no-op'ing
// silently. Revoked entries stay in the store as audit history but never
// stand as candidates: a re-minted label revokes by label again, pointed
// at the live mint.
func Revoke(dir, selector string, now time.Time) ([]Meta, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return nil, errors.New("pairing: revoke needs a label or hash prefix")
	}
	if selector == HomeLabel {
		return nil, revokeHomeError()
	}
	var out []Meta
	err := mutateStore(dir, func(doc *storeDoc) error {
		var byLabel, byPrefix []int
		revoked := false
		for i, m := range doc.Tokens {
			if m.RevokedAt != nil {
				if m.Label == selector {
					revoked = true
				}
				continue
			}
			if m.Label == selector {
				byLabel = append(byLabel, i)
			}
			if len(selector) >= minPrefix && strings.HasPrefix(strings.ToLower(m.Hash), strings.ToLower(selector)) {
				byPrefix = append(byPrefix, i)
			}
		}
		var cands []int
		switch {
		case len(byLabel) > 0:
			cands = byLabel
		case len(byPrefix) == 1:
			cands = byPrefix
		case len(byPrefix) > 1:
			return fmt.Errorf("pairing: %q matches %d tokens; revoke by a longer hash prefix", selector, len(byPrefix))
		default:
			if revoked {
				return fmt.Errorf("pairing: token %q is already revoked", selector)
			}
			return fmt.Errorf("pairing: no token matches %q", selector)
		}
		t := now.UTC()
		for _, i := range cands {
			if doc.Tokens[i].Label == HomeLabel {
				return revokeHomeError()
			}
			doc.Tokens[i].RevokedAt = &t
			out = append(out, doc.Tokens[i])
		}
		return nil
	})
	return out, err
}

func revokeHomeError() error {
	return fmt.Errorf("%s is this machine's own routing key — revoking it locks local writes while a serve is running. to rotate it: gadak pairing mint --label %s", HomeLabel, HomeLabel)
}

// minPrefix is the shortest hash prefix revoke accepts. `pairing list`
// shows 8 characters, so 8 is the natural floor.
const minPrefix = 8

// Authorize decides whether bearer may pass the gate at now. It fails
// closed: a store that cannot be read rejects, because tokens may exist;
// only a proven-absent store is VerdictOff. On accept it records
// last_used_at (throttled to one disk write per token per interval).
// Callers that must also know *which* token answered — the scope-aware
// gates (GDK-797) — use AuthorizeMeta.
func Authorize(dir, bearer string, now time.Time) (Verdict, error) {
	v, _, err := AuthorizeMeta(dir, bearer, now)
	return v, err
}

// AuthorizeMeta is Authorize returning the matched token on accept. The
// scope on that Meta is what lets a gate refuse a valid token minted for
// another surface: a serve token must not ride the origin passthrough,
// an origin token must not read the mirror REST. Meta is zero on
// every non-accept verdict.
func AuthorizeMeta(dir, bearer string, now time.Time) (Verdict, Meta, error) {
	doc, err := loadCached(dir)
	if err != nil {
		return VerdictReject, Meta{}, err
	}
	if doc == nil {
		return VerdictOff, Meta{}, nil
	}
	digest, _ := digestOf(bearer)
	anyActive := false
	for _, m := range doc.Tokens {
		if !m.Active(now) {
			continue
		}
		anyActive = true
		if digest != nil && digestMatches(m.Hash, digest) {
			touchLastUsed(dir, m.Hash, now)
			return VerdictAccept, m, nil
		}
	}
	if !anyActive {
		return VerdictOff, Meta{}, nil
	}
	return VerdictReject, Meta{}, nil
}

// AdmitsOrigin reports whether a token scope may ride the origin
// passthrough: origin (the device scope), local-routing (the home
// machine's own writes), and the empty scope of tokens minted before
// scopes mattered — those were origin tokens and must keep working.
// serve and terminal are the deliberate exclusions: the phone scope opens
// the mirror REST and the shell scope opens a PTY, neither opens raw REST.
func AdmitsOrigin(scope string) bool {
	switch scope {
	case "", ScopeOrigin, ScopeLocalRouting:
		return true
	}
	return false
}

// AdmitsTerminal reports whether a token scope may open a shell. Only
// ScopeTerminal does — not the empty scope of pre-scope tokens (they were
// minted when no terminal existed and must not silently acquire one), not
// local-routing, and above all not serve: a leaked phone token leaks the
// mirror's data, and it must never become a leak of the machine.
func AdmitsTerminal(scope string) bool {
	return scope == ScopeTerminal
}

// TokenActive reports whether the stored token with this hash id is
// active right now. It is the revoke watchdog's question (GDK-862): a live
// PTY session records the id of the token that opened it, and asking this
// on an interval is how `gadak pairing revoke` — which runs in a different
// process and can only edit the file — reaches a shell that is already
// open. Fails closed like Authorize: an unreadable store answers false, so
// a store that has gone missing cuts sessions rather than keeping them.
func TokenActive(dir, hash string, now time.Time) bool {
	if hash == "" {
		return false
	}
	doc, err := loadCached(dir)
	if err != nil || doc == nil {
		return false
	}
	for _, m := range doc.Tokens {
		if strings.EqualFold(m.Hash, hash) {
			return m.Active(now)
		}
	}
	return false
}

// Explain classifies a rejected bearer. Authorize remains the gate
// decision (and last_used_at); this is the reason the 401 body carries.
//
//	hash in store, RevokedAt set → revoked
//	hash in store, ExpiresAt elapsed → expired
//	empty bearer or hash not in the store → unknown
func Explain(dir, bearer string, now time.Time) (Verdict, Reason) {
	doc, err := loadCached(dir)
	if err != nil {
		return VerdictReject, ReasonUnknown
	}
	if doc == nil {
		return VerdictOff, ReasonUnknown
	}
	digest, ok := digestOf(bearer)
	anyActive := false
	var matched *Meta
	for i := range doc.Tokens {
		m := &doc.Tokens[i]
		if m.Active(now) {
			anyActive = true
		}
		if ok && digestMatches(m.Hash, digest) {
			matched = m
		}
	}
	if !anyActive {
		return VerdictOff, ReasonUnknown
	}
	if matched == nil {
		return VerdictReject, ReasonUnknown
	}
	if matched.RevokedAt != nil {
		return VerdictReject, ReasonRevoked
	}
	if now.After(matched.ExpiresAt) {
		return VerdictReject, ReasonExpired
	}
	return VerdictAccept, ""
}

// lastUsedInterval throttles last_used_at persistence: one write per token
// per interval. last_used is telemetry for `pairing list`, not an audit
// log — a per-request write would put disk IO on the passthrough hot path
// for no decision anyone makes from it.
const lastUsedInterval = 30 * time.Second

func touchLastUsed(dir, hash string, now time.Time) {
	cacheMu.Lock()
	entry := cache[dir]
	cacheMu.Unlock()
	if entry != nil {
		entry.luMu.Lock()
		last, wrote := entry.lastPersisted[hash]
		if wrote && now.Sub(last) < lastUsedInterval {
			entry.luMu.Unlock()
			return
		}
		entry.lastPersisted[hash] = now
		entry.luMu.Unlock()
	}
	// Re-read before writing: mint/revoke from another process (the usual
	// way tokens change) must not be clobbered by this stale copy.
	_ = mutateStore(dir, func(doc *storeDoc) error {
		t := now.UTC()
		for i := range doc.Tokens {
			if doc.Tokens[i].Hash == hash && doc.Tokens[i].RevokedAt == nil {
				doc.Tokens[i].LastUsedAt = &t
			}
		}
		return nil
	})
}

var (
	// cacheMu guards cache. The serve process calls Authorize per
	// passthrough request; stat-then-maybe-read keeps that at one stat.
	cacheMu sync.Mutex
	cache   = map[string]*cacheEntry{}
)

type cacheEntry struct {
	mu            sync.Mutex
	mod           time.Time
	size          int64
	doc           *storeDoc
	luMu          sync.Mutex
	lastPersisted map[string]time.Time
}

// loadCached returns the store for dir, re-reading when the file changed
// since the last load. The store is shared with `gadak pairing` running
// as a separate process, so freshness is decided by stat, not by trust.
func loadCached(dir string) (*storeDoc, error) {
	p := StorePath(dir)
	if p == "" {
		return nil, nil
	}
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		cacheMu.Lock()
		delete(cache, dir)
		cacheMu.Unlock()
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cacheMu.Lock()
	entry := cache[dir]
	cacheMu.Unlock()
	if entry == nil {
		entry = &cacheEntry{lastPersisted: map[string]time.Time{}}
		cacheMu.Lock()
		cache[dir] = entry
		cacheMu.Unlock()
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.doc != nil && entry.mod.Equal(fi.ModTime()) && entry.size == fi.Size() {
		return entry.doc, nil
	}
	doc, err := readStore(dir)
	if err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, nil
	}
	entry.mod, entry.size, entry.doc = fi.ModTime(), fi.Size(), doc
	return doc, nil
}

// readStore reads and parses the store file. Missing file is (nil, nil).
func readStore(dir string) (*storeDoc, error) {
	p := StorePath(dir)
	if p == "" {
		return nil, nil
	}
	data, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc storeDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("pairing: %s: %w", StoreRel, err)
	}
	return &doc, nil
}

// mutateStore applies fn to a freshly read store and writes it back
// atomically (temp + rename, 0600, like config.json). The read, the change and
// the write happen under a lock that also covers other processes: a serve
// recording last_used_at must not put back a token the CLI has just revoked.
func mutateStore(dir string, fn func(*storeDoc) error) error {
	p := StorePath(dir)
	if p == "" {
		return errors.New("pairing: no profile directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pairing: profile dir: %w", err)
	}
	unlock, err := filelock.Lock(p)
	if err != nil {
		return fmt.Errorf("pairing: %w", err)
	}
	defer unlock()
	cacheMu.Lock()
	entry := cache[dir]
	if entry == nil {
		entry = &cacheEntry{lastPersisted: map[string]time.Time{}}
		cache[dir] = entry
	}
	cacheMu.Unlock()
	entry.mu.Lock()
	defer entry.mu.Unlock()
	doc, err := readStore(dir)
	if err != nil {
		return err
	}
	if doc == nil {
		doc = &storeDoc{}
	}
	if err := fn(doc); err != nil {
		return err
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	// Unique staging via atomicfile: mint/rotate can run from serve and a
	// CLI verb at once, and a fixed .tmp let one truncate the other's
	// staging copy of the token store (GDK-1244).
	if err := atomicfile.WriteFile(p, "pairing-*.json", data); err != nil {
		return err
	}
	if fi, err := os.Stat(p); err == nil {
		entry.mod, entry.size, entry.doc = fi.ModTime(), fi.Size(), doc
	}
	return nil
}

// tokenPrefix marks a minted token so the log scrubber and the repository
// scanner can recognise one on its own (GDK-1819): 43 base64url characters
// look like anything. Tokens are compared by hash, so ones minted before the
// prefix keep working until they expire.
const tokenPrefix = "gdkp_"

func encodeToken(raw []byte) string {
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// digestOf hashes a presented bearer string for comparison. An empty
// bearer has no digest: missing is reject, not a hash of "".
func digestOf(bearer string) ([]byte, bool) {
	if bearer == "" {
		return nil, false
	}
	sum := sha256.Sum256([]byte(bearer))
	return sum[:], true
}

// digestMatches compares a stored hex hash against a digest in constant
// time. The inputs are digests, so timing exposure cannot reveal token
// bytes, but constant-time keeps the comparison shape uniform anyway.
func digestMatches(storedHex string, digest []byte) bool {
	raw, err := hex.DecodeString(storedHex)
	if err != nil || len(raw) != len(digest) {
		return false
	}
	return subtle.ConstantTimeCompare(raw, digest) == 1
}
