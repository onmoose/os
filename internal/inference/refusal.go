package inference

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Window names which share of the plan was used up, as the gateway names it.
const (
	Window5h   = "5h"
	WindowWeek = "week"
)

// Refusal is what the gateway answered an app's key: its code, and for
// CodeUsageWindowReached the window that is full and when it has room again.
// The gateway answers in OpenAI's shape ({"error": {"code": ...}}) or
// Anthropic's ({"type": "error", "error": {"code": ...}}); both carry the code
// and the two extra fields inside "error".
type Refusal struct {
	Code string
	// Window is Window5h or WindowWeek, empty for any other code or when the
	// answer did not say.
	Window string
	// OpensAt is when the app may ask again, zero when it is not known. It is
	// the answer's opens_at, or, when that is missing or not a time, now plus
	// Retry-After.
	OpensAt time.Time
}

// ParseRefusal reads a gateway error answer. ok is false when the body carries
// no code, so nothing can be said about it. now is the box's clock, used only
// to turn a Retry-After into a time.
func ParseRefusal(header http.Header, body []byte, now time.Time) (r Refusal, ok bool) {
	var b struct {
		Error struct {
			Code    string `json:"code"`
			Window  string `json:"window"`
			OpensAt string `json:"opens_at"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &b) != nil || strings.TrimSpace(b.Error.Code) == "" {
		return Refusal{}, false
	}
	r.Code = strings.TrimSpace(b.Error.Code)
	if r.Code != CodeUsageWindowReached {
		return r, true
	}
	if w := b.Error.Window; w == Window5h || w == WindowWeek {
		r.Window = w
	}
	if t, err := time.Parse(time.RFC3339, b.Error.OpensAt); err == nil {
		r.OpensAt = t.UTC()
	} else if secs, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After"))); err == nil && secs >= 1 {
		r.OpensAt = now.Add(time.Duration(secs) * time.Second).UTC()
	}
	return r, true
}
