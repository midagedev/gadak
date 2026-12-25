package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// The host policy (GDK-1966): the DNS names this serve answers by. The
// rebinding guard admits loopback, *.localhost, and IP literals by
// construction; a DNS name is exactly what it exists to refuse. But the
// product decision says reaching the tailnet address IS the credential — a
// name this list carries is a Host the serve answers on purpose, the way
// `tailscale serve` and --public-url forward it.
//
// HostNames owns the sources for the life of a serve and answers the policy of
// the moment; both guard layers (the top-level mux's and the Handler's own)
// and the mirror gate read that one answer (Handler.SetHostPolicyFn), so
// nothing else can widen between them. Membership admits the Host — it does not
// mint a token or anything else the pairing gates own. The owner login is
// the one identity half it also carries (GDK-1972): the terminal gate
// compares a viewer the tailscale daemon verified against it, and nothing
// else reads it.

// hostPolicyEntry is one admitted name with the surface that contributed it,
// so the startup line can say where each name came from.
type hostPolicyEntry struct {
	name   string // lower-cased, no port, no trailing dot
	source string // "--public-url" | "serve.publicUrls" | "tailscale"
}

// HostPolicy is the ordered set of admitted DNS names. Construct with
// NewHostPolicy; a nil or empty policy behaves exactly as the guard did
// before this type existed (every DNS name refused). All methods are
// nil-safe and read-only, so the guard's per-request consult needs no lock.
type HostPolicy struct {
	entries    []hostPolicyEntry
	ownerLogin string
}

// NewHostPolicy builds the policy from its three sources, in order: the
// repeatable --public-url flag, the stored serve.publicUrls config, and the
// Tailscale MagicDNS self name. Entries reduce to bare DNS names (scheme,
// port, and trailing dot drop); duplicates by name keep the first source;
// entries that do not name a host are skipped rather than widening
// anything — the flag and config surfaces validate their inputs and refuse
// with a sentence of their own.
func NewHostPolicy(flagURLs, configURLs []string, tsName string) *HostPolicy {
	p := &HostPolicy{}
	for _, u := range flagURLs {
		p.add(u, "--public-url")
	}
	for _, u := range configURLs {
		p.add(u, "serve.publicUrls")
	}
	if name, ok := policyHostName(tsName); ok && !p.Allows(name) {
		p.entries = append(p.entries, hostPolicyEntry{name: name, source: "tailscale"})
	}
	return p
}

func (p *HostPolicy) add(entry, source string) {
	name, ok := policyHostName(entry)
	if !ok || p.Allows(name) {
		return
	}
	p.entries = append(p.entries, hostPolicyEntry{name: name, source: source})
}

// policyHostName reduces one policy entry to the DNS name it admits: the
// host of an http(s) origin ("https://Name:8443/" → "name"), or a bare
// host[:port]. ok is false for anything else — empty entries, unparseable
// strings, paths, non-http schemes, IP literals (allowedHost admits those
// by construction; the policy names DNS names only).
func policyHostName(entry string) (string, bool) {
	v := strings.TrimSpace(entry)
	if v == "" {
		return "", false
	}
	var host string
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			(u.Path != "" && u.Path != "/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return "", false
		}
		host = u.Hostname()
	} else {
		if strings.ContainsAny(v, "/?#") {
			return "", false
		}
		host = v
		// One trailing :port is a host[:port]; any other colon (or a
		// non-numeric port) means the string never named a host.
		if i := strings.LastIndex(v, ":"); i >= 0 {
			if port := v[i+1:]; port == "" || strings.TrimLeft(port, "0123456789") != "" {
				return "", false
			}
			host = v[:i]
		}
		// Bracketed IPv6 bare form: unbracket so the IP-literal refusal
		// below sees it (allowedHost admits IP literals on its own).
		if len(host) >= 2 && host[0] == '[' && host[len(host)-1] == ']' {
			host = host[1 : len(host)-1]
		}
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" || net.ParseIP(host) != nil {
		return "", false
	}
	return host, true
}

// Allows reports whether name (a bare DNS name, any case) is on the policy.
// A nil policy admits nothing.
func (p *HostPolicy) Allows(name string) bool {
	if p == nil {
		return false
	}
	name = strings.ToLower(strings.TrimSpace(name))
	for _, e := range p.entries {
		if e.name == name {
			return true
		}
	}
	return false
}

// Names lists the admitted names in admission order (flag, config, probe).
func (p *HostPolicy) Names() []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.entries))
	for _, e := range p.entries {
		out = append(out, e.name)
	}
	return out
}

// Empty reports whether nothing is admitted — the pre-policy guard surface.
func (p *HostPolicy) Empty() bool {
	return p == nil || len(p.entries) == 0
}

// OwnerLogin is the tailnet login that owns this node, as the startup probe
// reported it — "" when the node has no owner (a tagged node) or the probe
// learned nothing. The terminal gate compares a verified viewer's login
// against it (GDK-1972); an empty owner means that comparison can never
// pass, which is exactly the pre-policy behavior.
func (p *HostPolicy) OwnerLogin() string {
	if p == nil {
		return ""
	}
	return p.ownerLogin
}

// WithTailscaleOwner records the node owner's login, from the same probe
// call that contributed the MagicDNS name so one `tailscale status` feeds
// both halves of the policy.
func (p *HostPolicy) WithTailscaleOwner(login string) *HostPolicy {
	if p == nil {
		return p
	}
	p.ownerLogin = strings.TrimSpace(login)
	return p
}

// Describe is the one-line form the serve startup log prints, each name
// with its source: "vps.example.ts.net (tailscale), gadak.example.com
// (--public-url)". Empty policy describes as "".
func (p *HostPolicy) Describe() string {
	if p.Empty() {
		return ""
	}
	parts := make([]string, 0, len(p.entries))
	for _, e := range p.entries {
		parts = append(parts, e.name+" ("+e.source+")")
	}
	return strings.Join(parts, ", ")
}

// TailscaleSelf is this machine's Tailscale state in one probe, best-effort:
// the tailscale binary on PATH, `status --json` with a 2s timeout, the
// Self.DNSName field with its trailing dot stripped, and — for the owner —
// Self.UserID resolved through the User map to its LoginName. Every probe
// failure mode — binary missing, command failing, timeout, unparseable
// output — answers ("", "") after exactly one stderr line; the serve must
// start without a tailnet. An owner that parses as nobody is not a failure:
// a tagged node (Self.Tags non-empty) is owned by no account, UserID 0
// names no account, and a User map without Self.UserID's entry resolves to
// nobody — each answers "" for the owner with the DNS name intact.
func TailscaleSelf() (dnsName, ownerLogin string) {
	return tailscaleSelf(tailscaleProbeTimeout)
}

const tailscaleProbeTimeout = 2 * time.Second

// TailscaleDNSName keeps the DNS-name-only surface the policy was first
// built on; the serve reads both halves from one probe (HostNames).
func TailscaleDNSName() string {
	dns, _ := TailscaleSelf()
	return dns
}

// tailscaleFallbackPaths covers a serve started by launchd or a login item,
// whose PATH has no brew directory, and the app-only macOS install, which puts
// nothing on any PATH (GDK-2039). Off macOS the package lands in /usr/bin.
var tailscaleFallbackPaths = []string{
	"/opt/homebrew/bin/tailscale",
	"/usr/local/bin/tailscale",
	"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
}

// TailscalePath is the tailscale CLI on PATH, then in tailscaleFallbackPaths.
func TailscalePath() (string, bool) {
	for _, p := range append([]string{"tailscale"}, tailscaleFallbackPaths...) {
		if found, err := exec.LookPath(p); err == nil {
			return found, true
		}
	}
	return "", false
}

func tailscaleSelf(timeout time.Duration) (dnsName, ownerLogin string) {
	self, err := probeTailscale(timeout)
	if err != nil {
		log.Printf("serve: %v — MagicDNS name not added to allowed hosts, tailnet owner not learned", err)
	}
	return self.name, self.owner
}

// tailscaleNode is one answer of the probe.
type tailscaleNode struct{ name, owner string }

func probeTailscale(timeout time.Duration) (tailscaleNode, error) {
	path, ok := TailscalePath()
	if !ok {
		return tailscaleNode{}, errors.New("no tailscale binary found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "status", "--json")
	// The timeout kills `tailscale`, but Output() also waits for the stdout
	// pipe to close, and a child the CLI spawned can hold it open past the
	// kill. WaitDelay bounds that wait so a hung probe costs the serve one
	// timeout, never a hang at startup.
	cmd.WaitDelay = timeout
	out, err := cmd.Output()
	if err != nil {
		return tailscaleNode{}, fmt.Errorf("tailscale status --json failed (%w)", err)
	}
	var st struct {
		Self struct {
			DNSName string   `json:"DNSName"`
			UserID  int64    `json:"UserID"`
			Tags    []string `json:"Tags"`
		} `json:"Self"`
		User map[string]struct {
			LoginName string `json:"LoginName"`
		} `json:"User"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return tailscaleNode{}, fmt.Errorf("tailscale status --json: %w", err)
	}
	var owner string
	if len(st.Self.Tags) == 0 && st.Self.UserID != 0 {
		if u, ok := st.User[strconv.FormatInt(st.Self.UserID, 10)]; ok {
			owner = strings.TrimSpace(u.LoginName)
		}
	}
	return tailscaleNode{name: strings.TrimSuffix(strings.TrimSpace(st.Self.DNSName), "."), owner: owner}, nil
}
