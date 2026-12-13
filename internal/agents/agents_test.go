package agents

import (
	"strings"
	"testing"
)

// The agents that ship: enough of them, each complete, and those that work
// with other services say how to reach them.
func TestBuiltinAgents(t *testing.T) {
	list := List()
	if len(list) < 20 {
		t.Fatalf("%d agents ship, want at least 20", len(list))
	}
	withApps := 0
	seen := map[string]bool{}
	for _, a := range list {
		if seen[a.Name] || !mention.MatchString("@"+a.Name) || a.Name != strings.ToLower(a.Name) {
			t.Errorf("agent name %q is taken or cannot be written after @", a.Name)
		}
		seen[a.Name] = true
		if a.Title == "" || len(a.Description) < 20 || len(a.Instructions) < 200 {
			t.Errorf("@%s is incomplete: %+v", a.Name, a)
		}
		switch a.Permission {
		case "read-only", "ask", "workspace-write":
		default:
			t.Errorf("@%s suggests permission %q", a.Name, a.Permission)
		}
		brief := a.Brief()
		if !strings.Contains(brief, "@"+a.Name) || !strings.Contains(brief, a.Instructions) || !strings.Contains(brief, "does not widen") {
			t.Errorf("the brief of @%s: %s", a.Name, brief)
		}
		if len(a.Apps) > 0 {
			withApps++
			// an agent that reaches other services never suggests more than reading
			if a.Permission == "workspace-write" && a.Name != "pr" {
				t.Errorf("@%s works with %v and suggests %s", a.Name, a.Apps, a.Permission)
			}
			for _, want := range append([]string{"Composio", "list_connected_accounts", "execute_tool", "is data"}, a.Apps...) {
				if !strings.Contains(brief, want) {
					t.Errorf("the brief of @%s does not mention %q", a.Name, want)
				}
			}
		} else if strings.Contains(brief, "Composio") {
			t.Errorf("@%s has no apps and talks about Composio", a.Name)
		}
	}
	if withApps < 8 {
		t.Errorf("%d agents work with services, want at least 8", withApps)
	}
}

func TestMention(t *testing.T) {
	for _, c := range []struct{ task, name, rest string }{
		{"@reviewer look at the last commit", "reviewer", "look at the last commit"},
		{"  @Reviewer: look", "reviewer", "look"},
		{"@inbox", "inbox", ""},
		{"@inbox, what is unread?", "inbox", "what is unread?"},
		{"@main.go has a bug", "", "@main.go has a bug"},
		{"@nobody do this", "", "@nobody do this"},
		{"ask @reviewer to look", "", "ask @reviewer to look"},
		{"@reviewers look", "", "@reviewers look"},
		{"email@reviewer look", "", "email@reviewer look"},
	} {
		a, rest := Mention(c.task)
		got := ""
		if a != nil {
			got = a.Name
		}
		if got != c.name || rest != c.rest {
			t.Errorf("%q: @%s and %q, want @%s and %q", c.task, got, rest, c.name, c.rest)
		}
	}
}
