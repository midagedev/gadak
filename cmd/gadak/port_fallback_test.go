package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestDecidePortBusy_SameProfileGadak(t *testing.T) {
	probe := func(port string) gadakProbe {
		return gadakProbe{IsGadak: true, Profile: "work"}
	}
	got := decidePortBusy("127.0.0.1:7777", false, "work", probe)
	if got.Action != portActionOpenExisting {
		t.Fatalf("action = %v, want openExisting", got.Action)
	}
	if !strings.Contains(got.ExistingURL, "7777") {
		t.Fatalf("ExistingURL = %q, want port 7777", got.ExistingURL)
	}
}

func TestDecidePortBusy_OtherProfileOrProcess(t *testing.T) {
	cases := []struct {
		name    string
		profile string
		probe   gadakProbe
		wantSub string // substring of occupant reason
	}{
		{
			name:    "other gadak profile",
			profile: "default",
			probe:   gadakProbe{IsGadak: true, Profile: "work"},
			wantSub: `gadak profile "work"`,
		},
		{
			name:    "empty vs named",
			profile: "",
			probe:   gadakProbe{IsGadak: true, Profile: "demo"},
			wantSub: `gadak profile "demo"`,
		},
		{
			name:    "not gadak",
			profile: "work",
			probe:   gadakProbe{},
			wantSub: "another process",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePortBusy("127.0.0.1:7777", false, tc.profile, func(string) gadakProbe {
				return tc.probe
			})
			if got.Action != portActionFallback {
				t.Fatalf("action = %v, want fallback", got.Action)
			}
			if !strings.Contains(got.Occupant, tc.wantSub) {
				t.Fatalf("Occupant = %q, want substring %q", got.Occupant, tc.wantSub)
			}
		})
	}
}

func TestDecidePortBusy_PinnedAddrFails(t *testing.T) {
	// Explicit --addr: never fall back; surface gadak identity when present.
	got := decidePortBusy("127.0.0.1:9001", true, "work", func(string) gadakProbe {
		return gadakProbe{IsGadak: true, Profile: "other"}
	})
	if got.Action != portActionFail {
		t.Fatalf("action = %v, want fail", got.Action)
	}
	if !strings.Contains(got.ErrDetail, "gadak") {
		t.Fatalf("ErrDetail = %q, want gadak mention", got.ErrDetail)
	}

	got2 := decidePortBusy("127.0.0.1:9001", true, "work", func(string) gadakProbe {
		return gadakProbe{}
	})
	if got2.Action != portActionFail {
		t.Fatalf("action = %v, want fail", got2.Action)
	}
}

func TestDecidePortBusy_PinnedSameProfileStillFails(t *testing.T) {
	// Pin means "this address or error" — even same-profile gadak must not
	// silently open-existing when the user forced the port? Spec rule 3:
	// "명시 addr였으면 폴백하지 않는다" and "점유자가 gadak로 식별되면 에러 메시지에 부가".
	// Open-existing (rule 1) only applies to default addr. Pinned → fail.
	got := decidePortBusy("127.0.0.1:7777", true, "work", func(string) gadakProbe {
		return gadakProbe{IsGadak: true, Profile: "work"}
	})
	if got.Action != portActionFail {
		t.Fatalf("action = %v, want fail (pinned never open-existing)", got.Action)
	}
	if !strings.Contains(got.ErrDetail, "gadak") {
		t.Fatalf("ErrDetail = %q, want gadak mention", got.ErrDetail)
	}
}

func TestBindListen_FallbackOnEADDRINUSE(t *testing.T) {
	// Real sockets: hold a port, then bind with fallback must land on the next free one.
	//
	// The three ports have to be ours, not merely the first the OS offered.
	// Asking for :0 and assuming port+1 is bindable and port+2 is free made
	// this test fail on whoever else happened to hold one of them — it went
	// red in CI on 2026-08-20 for a docs-only commit (run 32318614772). So
	// claim the triple first and only then release the one fallback must
	// find. The assertion below is unchanged: exactly port+2.
	var hold, hold2 net.Listener
	var port int
	for attempt := 0; ; attempt++ {
		if attempt == 20 {
			t.Skip("no run of three free loopback ports on this machine")
		}
		probe, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		_, portStr, err := net.SplitHostPort(probe.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		base, err := strconv.Atoi(portStr)
		if err != nil {
			t.Fatal(err)
		}
		next, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", base+1))
		if err != nil {
			probe.Close()
			continue
		}
		// port+2 must be free for the fallback to land there; hold it to
		// prove that, then release it right before the call under test.
		target, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", base+2))
		if err != nil {
			probe.Close()
			next.Close()
			continue
		}
		target.Close()
		hold, hold2, port = probe, next, base
		break
	}
	defer hold.Close()
	defer hold2.Close()

	want := fmt.Sprintf("127.0.0.1:%d", port)
	ln, bound, existing, _, err := bindListenDetail(want, false, "work",
		func(string) gadakProbe { return gadakProbe{} }, // not gadak
		net.Listen,
	)
	if err != nil {
		t.Fatalf("bindListenDetail: %v", err)
	}
	if existing != "" {
		t.Fatalf("unexpected existing URL %q", existing)
	}
	if ln == nil {
		t.Fatal("nil listener")
	}
	defer ln.Close()
	_, gotPort, err := net.SplitHostPort(bound)
	if err != nil {
		t.Fatal(err)
	}
	gotN, _ := strconv.Atoi(gotPort)
	if gotN != port+2 {
		t.Fatalf("bound port = %d, want %d (skipped busy %d and %d)", gotN, port+2, port, port+1)
	}
}

func TestBindListen_OpenExistingSameProfile(t *testing.T) {
	// A real HTTP server that answers with identity headers; bind must not
	// take another port when profile matches.
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/issues/sync/progress/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Gadak", "1")
		w.Header().Set("X-Gadak-Profile", "work")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"phase":"idle"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// httptest binds 127.0.0.1:port — parse it.
	u := strings.TrimPrefix(srv.URL, "http://")
	host, port, err := net.SplitHostPort(u)
	if err != nil {
		t.Fatal(err)
	}
	if host != "127.0.0.1" {
		// Some environments use localhost; force loopback probe path via real listen.
		t.Skipf("httptest host %q not 127.0.0.1", host)
	}
	addr := net.JoinHostPort(host, port)

	// Occupy the same port with a plain listener so bind fails with EADDRINUSE.
	// The httptest server already holds it.
	ln, bound, existing, _, err := bindListenDetail(addr, false, "work",
		func(p string) gadakProbe {
			return probeGadakOnPort(p, 700*time.Millisecond)
		},
		net.Listen,
	)
	if err != nil {
		t.Fatalf("bindListenDetail: %v", err)
	}
	if ln != nil {
		ln.Close()
		t.Fatal("expected nil listener for open-existing")
	}
	if bound != "" {
		t.Fatalf("bound = %q, want empty", bound)
	}
	if existing == "" || !strings.Contains(existing, port) {
		t.Fatalf("existing = %q, want URL with port %s", existing, port)
	}
}

func TestIsAddrInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_, err = net.Listen("tcp", addr)
	if err == nil {
		t.Fatal("expected second listen to fail")
	}
	if !isAddrInUse(err) {
		t.Fatalf("isAddrInUse(%v) = false", err)
	}
	ln.Close()
	if isAddrInUse(errors.New("something else")) {
		t.Fatal("plain error should not match")
	}
	if isAddrInUse(syscall.EADDRINUSE) {
		// direct sentinel should match via errors.Is
	} else {
		// wrap it
		if !isAddrInUse(fmt.Errorf("wrap: %w", syscall.EADDRINUSE)) {
			t.Fatal("wrapped EADDRINUSE should match")
		}
	}
}

func TestShiftPort(t *testing.T) {
	got, err := shiftPort("127.0.0.1:7777", 4)
	if err != nil {
		t.Fatal(err)
	}
	if got != "127.0.0.1:7781" {
		t.Fatalf("got %q", got)
	}
}

// The installed service waits for a serve of its own profile, and for nothing
// else (GDK-2243).
func TestWaitForPort(t *testing.T) {
	same, other := gadakProbe{IsGadak: true, Profile: "work"}, gadakProbe{IsGadak: true, Profile: "home"}
	for name, c := range map[string]struct {
		seen  []gadakProbe
		waits int
	}{
		"free":          {[]gadakProbe{{}}, 0},
		"other profile": {[]gadakProbe{other}, 0},
		"same profile":  {[]gadakProbe{same, same, same, {}}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			waits := 0
			waitForPort("127.0.0.1:7777", "work",
				func(string) gadakProbe { return c.seen[waits] },
				func(time.Duration) { waits++ })
			if waits != c.waits {
				t.Errorf("waited %d times, want %d", waits, c.waits)
			}
		})
	}
}

func TestUnderService(t *testing.T) {
	t.Setenv("XPC_SERVICE_NAME", serviceLabel)
	t.Setenv("SYSTEMD_EXEC_PID", "")
	if underService("") {
		t.Error("a child that inherited launchd's variable is not the service")
	}
	t.Setenv("SYSTEMD_EXEC_PID", strconv.Itoa(os.Getpid()))
	if !underService("") {
		t.Error("systemd started this process")
	}
}
