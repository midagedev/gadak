package server

import (
	"context"
	"errors"
	"log"
	"sync/atomic"
	"time"
)

// HostNames is the one owner of the DNS names a running serve answers by. Two
// of its three sources can change while the serve runs: the stored
// serve.publicUrls, and what Tailscale says this machine is called, which is
// nothing at all when a login service starts gadak first (GDK-2195).
type HostNames struct {
	flagURLs []string
	stored   func() []string
	node     atomic.Pointer[tailscaleNode]
}

// NewHostNames takes the --public-url flags and a reader of the stored
// serve.publicUrls.
func NewHostNames(flagURLs []string, stored func() []string) *HostNames {
	n := &HostNames{flagURLs: flagURLs, stored: stored}
	n.node.Store(&tailscaleNode{})
	return n
}

// Policy is the allowlist as of now.
func (n *HostNames) Policy() *HostPolicy {
	node := n.node.Load()
	return NewHostPolicy(n.flagURLs, n.stored(), node.name).WithTailscaleOwner(node.owner)
}

// PhoneURLs is the phone's address list as of now, for a serve on listenAddr.
func (n *HostNames) PhoneURLs(listenAddr string) []string {
	public := append(append([]string{}, n.flagURLs...), n.stored()...)
	return PhoneURLs(listenAddr, public, n.node.Load().name)
}

// The pause between two questions doubles from the first to the second.
var tailscaleRetryFrom, tailscaleRetryTo = 5 * time.Second, 5 * time.Minute

// FollowTailscale asks Tailscale for this machine's name and owner. When it
// has no answer yet, it keeps asking in the background, ever more rarely,
// until it gets one or ctx ends. It says once that there is no answer, and
// prints the resulting names once there are any.
func (n *HostNames) FollowTailscale(ctx context.Context) {
	if n.askTailscale(true) {
		return
	}
	go func() {
		for pause := tailscaleRetryFrom; ; pause = min(2*pause, tailscaleRetryTo) {
			select {
			case <-ctx.Done():
				return
			case <-time.After(pause):
			}
			if n.askTailscale(false) {
				return
			}
		}
	}()
}

// NamesNow are the names a serve on this machine answers by without a flag:
// stored plus what Tailscale says, asked once. For a command that has no
// running serve in its process.
func NamesNow(stored []string) []string {
	node, _ := probeTailscale(tailscaleProbeTimeout)
	return NewHostPolicy(nil, stored, node.name).Names()
}

func (n *HostNames) askTailscale(first bool) (answered bool) {
	node, err := probeTailscale(tailscaleProbeTimeout)
	if err == nil {
		n.node.Store(&node)
		if node.name == "" {
			err = errors.New("tailscale has no name for this machine")
		}
	}
	answered = err == nil
	if first && !answered {
		log.Printf("serve: %v — not answering by a MagicDNS name yet; still asking", err)
	}
	if first || answered {
		if d := n.Policy().Describe(); d != "" {
			log.Printf("serve: hosts: %s", d)
		}
	}
	return answered
}
