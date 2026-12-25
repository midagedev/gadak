package server

import (
	"strings"
	"testing"
	"time"
)

// GDK-2195: a serve that starts before Tailscale must answer by the machine's
// name once Tailscale is up, and the stored names must not need a restart.
func TestHostNamesFollowTailscaleAndTheStoredNames(t *testing.T) {
	defer func(d time.Duration) { tailscaleRetryFrom = d }(tailscaleRetryFrom)
	tailscaleRetryFrom = 20 * time.Millisecond

	fakeTailscale(t, `starting`, 0)
	stored := []string{}
	n := NewHostNames(nil, func() []string { return stored })
	n.FollowTailscale(t.Context())
	if got := n.Policy().Names(); len(got) != 0 {
		t.Fatalf("names before Tailscale answers: %v", got)
	}

	stored = []string{"https://gadak.example.com"}
	if !n.Policy().Allows("gadak.example.com") {
		t.Fatal("a name stored while the serve runs is not admitted")
	}

	fakeTailscale(t, `{"Self":{"DNSName":"vps.example.ts.net.","UserID":7},"User":{"7":{"LoginName":"owner@example.com"}}}`, 0)
	deadline := time.Now().Add(10 * time.Second)
	for !n.Policy().Allows("vps.example.ts.net") {
		if time.Now().After(deadline) {
			t.Fatal("the name was never learned")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := n.Policy().OwnerLogin(); got != "owner@example.com" {
		t.Fatalf("owner = %q", got)
	}
	urls := strings.Join(n.PhoneURLs("0.0.0.0:7777"), " ")
	if !strings.Contains(urls, "vps.example.ts.net:7777") || !strings.Contains(urls, "gadak.example.com") {
		t.Fatalf("phone urls = %s", urls)
	}
}
