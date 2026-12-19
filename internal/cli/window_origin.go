package cli

import (
	"net/url"
	"strings"
)

// sameDashboard says whether target, a page the app window is about to show,
// belongs to the dashboard at home. Only those are shown in the window: the
// window has no address bar, so another site there could pass itself off as
// Kite. A blob: address counts as the page that made it.
func sameDashboard(home, target string) bool {
	h, err := url.Parse(home)
	if err != nil {
		return false
	}
	if rest, ok := strings.CutPrefix(target, "blob:"); ok {
		target = rest
	}
	t, err := url.Parse(target)
	if err != nil || t.Host == "" || t.User != nil {
		return false
	}
	return strings.EqualFold(h.Scheme, t.Scheme) && strings.EqualFold(h.Hostname(), t.Hostname()) && originPort(h) == originPort(t)
}

func originPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}
