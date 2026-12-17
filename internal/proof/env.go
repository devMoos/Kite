package proof

// Env is what the worth of a learned artifact depends on: the model that
// used it and the checks that judged it. Its id is the hash of its canonical
// JSON, so the same environment has the same id however it was put together.
type Env struct {
	ModelProvider string `json:"model_provider"`
	Model         string `json:"model"`
	// Suite is the hash of the task suite a verdict was reached on. It is
	// part of a verdict's environment, not of what makes an admitted
	// artifact stale: see SameModel.
	Suite string `json:"suite,omitempty"`
	// Project is the hash of the project's file of checks
	// (.kite/project.yaml), Apps the hash of the names and versions of the
	// apps (MCP servers) that are switched on, Kite the version that ran
	// the admission. Which of them make an admitted artifact stale is a
	// choice: see Changed.
	Project string `json:"project,omitempty"`
	Apps    string `json:"apps,omitempty"`
	Kite    string `json:"kite,omitempty"`
}

// Parts of an environment that can be watched for a change.
const (
	WatchModel   = "model"
	WatchProject = "project"
	WatchApps    = "apps"
	WatchKite    = "kite"
)

// DefaultWatch is what is watched when a configuration names nothing: the
// model and the project's checks. Apps and the version of Kite change too
// often to pay for a revalidation each time unless somebody asks for it.
func DefaultWatch() []string { return []string{WatchModel, WatchProject} }

// ValidWatch reports whether s names a part that can be watched.
func ValidWatch(s string) bool {
	return s == WatchModel || s == WatchProject || s == WatchApps || s == WatchKite
}

// Changed says in what the environment now differs from this one, the one
// a verdict was reached in, among the watched parts; "" when in nothing. A
// part the verdict did not record (one reached before the part existed) is
// not compared.
func (e Env) Changed(now Env, watch []string) string {
	for _, w := range watch {
		switch w {
		case WatchModel:
			if !e.SameModel(now) {
				return "it was proven with " + e.Model + ", runs now use " + now.Model
			}
		case WatchProject:
			if e.Project != "" && e.Project != now.Project {
				return "the project's checks (.kite/project.yaml) changed since it was proven"
			}
		case WatchApps:
			if e.Apps != "" && e.Apps != now.Apps {
				return "the apps that are switched on changed since it was proven"
			}
		case WatchKite:
			if e.Kite != "" && e.Kite != now.Kite {
				return "it was proven with Kite " + e.Kite + ", this is " + now.Kite
			}
		}
	}
	return ""
}

// ID is the content hash of the environment.
func (e Env) ID() string {
	c, err := CanonicalValue(e)
	if err != nil {
		panic(err) // a struct of strings always encodes
	}
	return Hash(c)
}

// SameModel reports whether two environments run the same model. A change
// of model is what sends admitted artifacts back to be proven again.
func (e Env) SameModel(o Env) bool {
	return e.ModelProvider == o.ModelProvider && e.Model == o.Model
}
