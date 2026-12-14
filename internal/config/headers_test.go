package config

import "testing"

func TestRequestHeaders(t *testing.T) {
	// OpenCode's gateway needs a session ID, also for an entry that has no headers
	for _, base := range []string{"https://opencode.ai/inference/go/openai/v1", "https://opencode.ai/zen/v1"} {
		h := Provider{BaseURL: base}.RequestHeaders("s-123")
		if h["x-opencode-session"] != "s-123" {
			t.Errorf("%s: headers %v, want the session", base, h)
		}
	}
	// the user's own value wins, whatever its case, and is not sent twice
	h := Provider{BaseURL: "https://opencode.ai/zen/v1", Headers: map[string]string{"X-OpenCode-Session": "mine-{session}", "X-Team": "a"}}.RequestHeaders("s-1")
	if len(h) != 2 || h["X-OpenCode-Session"] != "mine-s-1" || h["X-Team"] != "a" {
		t.Errorf("headers %v", h)
	}
	// other providers get only what they were given
	for _, base := range []string{"https://api.deepseek.com/v1", "https://notopencode.ai/v1", "http://127.0.0.1:11434/v1", ":bad"} {
		if h := (Provider{BaseURL: base}).RequestHeaders("s"); len(h) != 0 {
			t.Errorf("%s: headers %v, want none", base, h)
		}
	}
}
