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
