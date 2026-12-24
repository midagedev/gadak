package origin

import (
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
)

// GDK-2139: a desktop app and an installed service never see a shell's
// environment, so the stored setting has to reach every origin client.
func TestRequestTimeoutSettingReachesEveryClient(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	t.Setenv("GADAK_HTTP_TIMEOUT", "")
	config.SetProfile("")
	for name, tc := range map[string]struct {
		cfg    config.Config
		linear bool
		wiki   bool
	}{
		"cloud":  {cfg: config.Config{Site: "https://x.atlassian.net", Email: "a@example.com", Token: "t"}, wiki: true},
		"server": {cfg: config.Config{Kind: config.OriginJiraServer, Site: "https://jira.example.com", Token: "t"}},
		"linear": {cfg: config.Config{Linear: &config.LinearConfig{APIKey: "k"}}, linear: true},
	} {
		t.Run(name, func(t *testing.T) {
			tc.cfg.RequestTimeoutSec = 600
			const want = 10 * time.Minute
			if tc.linear {
				c, err := Linear(&tc.cfg)
				if err != nil {
					t.Fatal(err)
				}
				if c.HTTP.Timeout != want {
					t.Errorf("linear timeout = %s, want %s", c.HTTP.Timeout, want)
				}
				return
			}
			c, err := Client(&tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			if c.HTTP.Timeout != want {
				t.Errorf("jira timeout = %s, want %s", c.HTTP.Timeout, want)
			}
			if tc.wiki {
				w, err := Wiki(&tc.cfg)
				if err != nil {
					t.Fatal(err)
				}
				if w.HTTP.Timeout != want {
					t.Errorf("wiki timeout = %s, want %s", w.HTTP.Timeout, want)
				}
			}
		})
	}
}
