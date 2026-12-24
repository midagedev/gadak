package httppolicy

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIsRetryable(t *testing.T) {
	// Matches atlhttp TestDoRawRetryPolicyByStatus's read column.
	want := map[int]bool{
		200: false, 201: false, 400: false, 401: false, 403: false, 404: false,
		422: false, 429: true, 500: true, 501: false, 502: true, 503: true,
		504: true, 505: false,
	}
	for code, retry := range want {
		if got := IsRetryable(code); got != retry {
			t.Errorf("IsRetryable(%d) = %v, want %v", code, got, retry)
		}
	}
}

func TestIsRetryableWrite(t *testing.T) {
	// Matches atlhttp TestDoRawRetryPolicyByStatus's mutating column.
	want := map[int]bool{
		200: false, 429: true, 500: false, 502: false, 503: true, 504: false,
	}
	for code, retry := range want {
		if got := IsRetryableWrite(code); got != retry {
			t.Errorf("IsRetryableWrite(%d) = %v, want %v", code, got, retry)
		}
	}
}

func TestMaxBodyIs64MiB(t *testing.T) {
	if MaxBody != 64<<20 {
		t.Errorf("MaxBody = %d, want 64<<20", MaxBody)
	}
}

func TestSnippet(t *testing.T) {
	if got := Snippet([]byte("  hi\n")); got != "hi" {
		t.Errorf("trim = %q", got)
	}
	s := strings.Repeat("a", 400)
	if got := Snippet([]byte(s)); got != s {
		t.Errorf("400-char body must not grow an ellipsis")
	}
	if got := Snippet([]byte(s + "b")); got != s+"…" {
		t.Errorf("truncate = len %d", len(got))
	}
}

func TestWaitRetryAfterBeatsBackoff(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := Wait(ctx, 0, 0, "1", nil)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("Wait returned nil, want DeadlineExceeded — Retry-After:1 must beat Backoff=0")
	}
	if elapsed < 20*time.Millisecond {
		t.Errorf("elapsed %s: Wait returned too fast to have used Retry-After:1", elapsed)
	}
}

func TestWaitRetryAfterZeroUsesBackoff(t *testing.T) {
	start := time.Now()
	if err := Wait(context.Background(), time.Millisecond, 0, "0", nil); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed >= time.Second {
		t.Errorf("Retry-After 0 must not sleep a whole second (elapsed %s)", elapsed)
	}
}

func TestWaitRecordsMeter(t *testing.T) {
	var m Meter
	if err := Wait(context.Background(), 2*time.Millisecond, 0, "", &m); err != nil {
		t.Fatal(err)
	}
	if got := m.Snapshot().WaitMS; got <= 0 {
		t.Errorf("WaitMS = %d, want > 0", got)
	}
}

func TestWaitZeroDelayReturnsCtxErr(t *testing.T) {
	// d<=0 (Backoff 0, Retry-After empty or "0") returns ctx.Err() without sleeping.
	if err := Wait(context.Background(), 0, 0, "", nil); err != nil {
		t.Errorf("background + zero delay: %v", err)
	}
	if err := Wait(context.Background(), 0, 0, "0", nil); err != nil {
		t.Errorf("Retry-After 0: %v", err)
	}
}

func TestDefaultRetryBudget(t *testing.T) {
	if DefaultRetries != 5 || DefaultBackoff != time.Second {
		t.Fatalf("defaults Retries=%d Backoff=%s, want 5, 1s", DefaultRetries, DefaultBackoff)
	}
}

func TestTimeoutFromEnv(t *testing.T) {
	for v, want := range map[string]time.Duration{
		"":     60 * time.Second,
		"5m":   5 * time.Minute,
		"300":  5 * time.Minute,
		"0":    0,
		"-5":   60 * time.Second,
		"soon": 60 * time.Second,
	} {
		if got := timeoutFromEnv(v); got != want {
			t.Errorf("timeoutFromEnv(%q) = %s, want %s", v, got, want)
		}
	}
}

func TestWaitDoesNotUseTimeAfter(t *testing.T) {
	b, err := os.ReadFile("policy.go")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "time.After") {
		t.Fatal("Wait must use time.NewTimer so a cancelled ctx Stops the timer")
	}
}

func TestTimeoutPrefersTheVariable(t *testing.T) {
	t.Setenv("GADAK_HTTP_TIMEOUT", "")
	if got := Timeout(300); got != 5*time.Minute {
		t.Errorf("Timeout(300) = %s, want the setting", got)
	}
	if got := Timeout(0); got != DefaultTimeout() {
		t.Errorf("Timeout(0) = %s, want the default", got)
	}
	t.Setenv("GADAK_HTTP_TIMEOUT", "7")
	if got := Timeout(300); got != DefaultTimeout() {
		t.Errorf("Timeout(300) with the variable set = %s, want the variable's value", got)
	}
}
