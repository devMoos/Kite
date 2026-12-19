package tools

import (
	"context"
	"encoding/json"
	"testing"
)

type memRec struct{ kinds []string }

func (m *memRec) Remember(_ context.Context, kind, _ string, _ []string) (int64, error) {
	m.kinds = append(m.kinds, kind)
	return 1, nil
}
func (m *memRec) Recall(context.Context, string, int) ([]string, error) { return nil, nil }

// remember takes only the kinds it advertises: a lesson would reach every
// later prompt without the proof a learned lesson goes through.
func TestRememberRefusesALesson(t *testing.T) {
	m := &memRec{}
	env := &Env{Memory: m}
	for kind, ok := range map[string]bool{"lesson": false, "bogus": false, "preference": true, "fact": true} {
		raw, _ := json.Marshal(map[string]any{"kind": kind, "content": "x"})
		_, err := remember{}.Run(context.Background(), env, raw)
		if (err == nil) != ok {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if len(m.kinds) != 2 {
		t.Fatalf("stored: %v", m.kinds)
	}
}
