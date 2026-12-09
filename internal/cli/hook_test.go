package cli

import (
	"testing"
	"time"

	"github.com/devmoos/kite/internal/hooks"
)

// Every sample "kite hook test" sends passes the signature check of its kind
// and names an event.
func TestHookSamplesVerify(t *testing.T) {
	for _, kind := range hooks.Kinds {
		h := &hooks.Hook{Name: "x", Kind: kind, Secret: hooks.NewSecret()}
		body, ev := sample(kind, "", "")
		d, err := hooks.Verify(h, hooks.Sign(h, body, time.Now(), ev, "id-1"), body, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if d.Event == "" {
			t.Errorf("%s: no event", kind)
		}
	}
}
