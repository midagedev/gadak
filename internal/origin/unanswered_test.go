package origin

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/httppolicy"
	"github.com/midagedev/gadak/internal/pairing"
)

// GDK-2134: on a paired workspace a write the home serve received and did not
// answer must not fold into "cannot reach the home serve", in either shape the
// failure arrives in.
func TestFoldPairedErrorKeepsAnUnansweredWrite(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	config.SetProfile("")
	paired := config.Config{Kind: config.KindConnected}
	if err := paired.Save(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	if err := pairing.SaveRemote(cfg.Directory(), pairing.Remote{Endpoint: "http://127.0.0.1:1", Token: "t"}); err != nil {
		t.Fatal(err)
	}
	for name, cause := range map[string]error{
		"timeout":            context.DeadlineExceeded,
		"connection reset":   &net.OpError{Op: "read", Err: errors.New("connection reset by peer")},
		"already folded EOF": unreachableError("http://127.0.0.1:1"),
	} {
		got := FoldPairedError(cfg, &httppolicy.UnansweredError{Err: cause})
		if !strings.Contains(got.Error(), "may already be saved") {
			t.Errorf("%s: %v", name, got)
		}
	}
}
