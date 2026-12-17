package origin

import (
	"testing"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/pairing"
)

// TestDescribeNamesEveryRemoteOrigin: the MCP status tool hands this string
// to a host with no shell. It said "jira" for a paired workspace and for
// Jira Server, and "jira+linear" for one that only has Linear (GDK-1799).
func TestDescribeNamesEveryRemoteOrigin(t *testing.T) {
	linear := &config.LinearConfig{APIKey: "k"}
	for _, tc := range []struct {
		name string
		cfg  config.Config
		pair bool
		want string
	}{
		{"jira", config.Config{Site: "https://x.atlassian.net"}, false, "jira"},
		{"jira with linear", config.Config{Site: "https://x.atlassian.net", Linear: linear}, false, "jira+linear"},
		{"jira server", config.Config{Kind: config.OriginJiraServer, Site: "https://jira.example.com"}, false, "jira-server"},
		{"linear only", config.Config{Linear: linear}, false, "linear"},
		{"paired", config.Config{Kind: config.KindConnected}, true, "paired gadak serve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GADAK_HOME", t.TempDir())
			config.SetProfile("")
			if err := tc.cfg.Save(); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.LoadFor("")
			if err != nil {
				t.Fatal(err)
			}
			if tc.pair {
				if err := pairing.SaveRemote(cfg.Directory(), pairing.Remote{Endpoint: "http://127.0.0.1:1", Token: "t"}); err != nil {
					t.Fatal(err)
				}
			}
			if kind, got := Describe(cfg); kind != config.KindConnected || got != tc.want {
				t.Errorf("Describe = %q, %q; want connected, %q", kind, got, tc.want)
			}
		})
	}
}
