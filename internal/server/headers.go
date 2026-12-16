package server

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
)

var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

// pageCSP is the content policy every answer carries. The dashboard loads
// its code, styles and fonts from this server only; the one script written
// into the page itself is named by its hash, so a script that got into a
// page some other way does not run. Pictures in an agent's answer may come
// from elsewhere, and nothing may put the dashboard in a frame.
func pageCSP() string {
	scripts := "'self'"
	if page, err := webFS.ReadFile("web/index.html"); err == nil {
		for _, m := range inlineScript.FindAllSubmatch(page, -1) {
			sum := sha256.Sum256(m[1])
			scripts += " 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		}
	}
	return strings.Join([]string{
		"default-src 'self'",
		"script-src " + scripts,
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob: https:",
		"connect-src 'self'",
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		"frame-ancestors 'none'",
	}, "; ")
}
