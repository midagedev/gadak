package origin

import (
	"errors"
	"net/http"

	"github.com/midagedev/gadak/internal/httppolicy"
)

// Unanswered reports whether err is a write that went out and got no answer:
// the origin may have applied it, so it is neither a refusal nor an origin out
// of reach (GDK-2134).
func Unanswered(err error) bool {
	var u *httppolicy.UnansweredError
	return errors.As(err, &u)
}

// Stream sends a request for file bytes. hc.Timeout limits how long the other
// side may stay silent, not how long the file may take (GDK-2135).
func Stream(hc *http.Client, req *http.Request) (*http.Response, error) {
	return httppolicy.DoStream(hc, req)
}
