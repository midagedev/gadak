package main

import "testing"

// An ordinary launch — no arguments, a deep link, another flag — must never
// turn into the notice process: that one opens no store and exits when its
// stdin closes.
func TestOrdinaryLaunchesAreNotTheUpgradeNotice(t *testing.T) {
	for _, args := range [][]string{nil, {}, {"gadak://view?issue=NMB-1"}, {"--print-window-chrome"}} {
		if runUpgradeSplashIfRequested(args) {
			t.Errorf("args %q ran the notice", args)
		}
	}
}
