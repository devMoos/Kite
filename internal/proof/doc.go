// Package proof decides whether something Kite learned may be used.
//
// What an agent learns from its own runs (a lesson) or is handed as a skill
// is procedural knowledge, and knowledge nobody checked makes an agent worse
// more often than better. Under proof, a learned artifact is a candidate
// until it is shown to help: the same tasks are run with and without it, a
// task that passed without it and fails with it rejects it at once, and a
// sequential test decides whether the improvement is real. What was admitted
// is tied to the environment it was proven in; when that changes, it is set
// aside until it is proven again.
//
// The package holds the parts that need no agent: canonical hashing, the
// environment fingerprint, the life of an artifact and the statistics of
// admission.
package proof
