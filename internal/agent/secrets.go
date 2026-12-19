package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/devmoos/kite/internal/policy"
	"github.com/devmoos/kite/internal/sandbox"
	"github.com/devmoos/kite/internal/store"
	"github.com/devmoos/kite/internal/vault"
)

// Blind secret use. The model never sees a vault value: it writes the
// placeholder {{secret:name}} in the arguments of http_request or run_shell,
// and Kite puts the value in only at the moment of execution, after the policy
// gate and after the user approved that secret for that target. Tool output
// and events go through the redactor, so the value does not come back either.

var secretRef = regexp.MustCompile(`\{\{\s*secret:([A-Za-z0-9_.\-]+)\s*\}\}`)

// keyShapes are common credential formats. Writing one into a file is almost
// always a mistake, so the user is asked first.
var keyShapes = []struct {
	name string
	re   *regexp.Regexp
}{
	{"an API key (sk-…)", regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{24,}`)},
	{"a GitHub token", regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,}|\bgithub_pat_[A-Za-z0-9_]{40,}`)},
	{"an AWS access key", regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"a Slack token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{20,}`)},
	{"a private key", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
}

// secretNames returns the distinct secret names referenced in raw arguments.
func secretNames(args string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range secretRef.FindAllStringSubmatch(args, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

// secretTarget names where a tool call would send a secret: the host for
// http_request, the program and its subcommand for run_shell ("shell:gh
// api"). A yes for one program is not a yes for every later command: the
// secret given to gh is not then piped to curl.
func secretTarget(tool string, act policy.Action) (string, error) {
	switch tool {
	case "run_shell":
		return shellTarget(act.Command), nil
	case "http_request":
		u, err := url.Parse(act.URL)
		if err != nil || u.Host == "" || strings.ContainsAny(u.Host, "{}") {
			return "", errors.New("a secret can only be sent to a fixed host: write the host in the URL literally")
		}
		if u.User != nil {
			// "https://api.github.com@evil.example/" reads like one host and is another
			return "", errors.New("a secret is not sent to a URL with a user name in it (user@host)")
		}
		if u.Scheme != "https" && !isLoopbackHost(u.Hostname()) {
			return "", errors.New("a secret is only sent over https")
		}
		return u.Host, nil
	}
	return "", fmt.Errorf("{{secret:…}} only works in http_request and run_shell, not in %s", tool)
}

// subcommandRE is what a subcommand looks like (api, repo, install), as
// against an argument (a path, a format, a flag).
var subcommandRE = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// shellTarget names the programs of a command line that are given a
// secret: each segment that holds a placeholder, as its program and first
// argument when that is a subcommand. A line Kite cannot read is named by
// its whole text, so a yes covers exactly that line.
func shellTarget(command string) string {
	info := policy.ParseShell(command)
	if info.Complex {
		return "shell=" + strings.TrimSpace(command)
	}
	var keys []string
	seen := map[string]bool{}
	for _, seg := range info.Segments {
		if len(seg.Words) == 0 || !secretRef.MatchString(seg.Raw) {
			continue
		}
		key := strings.ToLower(policy.CommandName(seg.Words[0]))
		if len(seg.Words) > 1 && subcommandRE.MatchString(seg.Words[1]) {
			key += " " + seg.Words[1]
		}
		if !seen[key] {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return "shell=" + strings.TrimSpace(command)
	}
	sort.Strings(keys)
	return "shell:" + strings.Join(keys, ",")
}

// isLoopbackHost reports whether h is this machine. Only the literal name
// "localhost" and loopback IP addresses count: "127.evil.example" is a name
// someone else controls.
func isLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// vaultSecrets reads the vault's plugin secrets (provider keys are not offered
// to the model).
func (a *Agent) vaultSecrets() (map[string]string, error) {
	for r := a; r != nil; r = r.parent {
		if r.opts.NoSecrets {
			return nil, errors.New("this run has no secret vault")
		}
	}
	if a.deps.Vault == nil {
		return nil, errors.New("this run has no secret vault")
	}
	all, err := a.deps.Vault.All()
	if errors.Is(err, vault.ErrLocked) {
		return nil, errors.New("the secret vault is locked; the user has to enter the passphrase (in the terminal that started Kite, or on the Secrets page)")
	}
	if err != nil {
		return nil, err
	}
	for k := range all {
		if strings.HasPrefix(k, "provider.") {
			delete(all, k)
		}
	}
	return all, nil
}

// prepareSecrets resolves the placeholders of one call. It returns the
// arguments to execute with, extra environment for shell commands, and a
// denial message when the call must not run.
func (a *Agent) prepareSecrets(ctx context.Context, tool string, act policy.Action, args json.RawMessage, names []string) (json.RawMessage, []string, string) {
	target, err := secretTarget(tool, act)
	if err != nil {
		return nil, nil, err.Error()
	}
	all, err := a.vaultSecrets()
	if err != nil {
		return nil, nil, err.Error()
	}
	var missing []string
	for _, n := range names {
		if _, ok := all[n]; !ok {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		have := make([]string, 0, len(all))
		for k := range all {
			have = append(have, k)
		}
		sort.Strings(have)
		msg := "no secret named " + strings.Join(missing, ", ") + " in the vault."
		if len(have) > 0 {
			msg += " Stored names: " + strings.Join(have, ", ") + "."
		}
		return nil, nil, msg + " The user can add it with `kite secrets set <name>` or on the Secrets page."
	}

	// First use of a secret for a target in this run needs the user's yes.
	for _, n := range names {
		key := n + "@" + target
		if a.secretGrants[key] {
			continue
		}
		if a.deps.Approver == nil || a.opts.Subagent {
			return nil, nil, fmt.Sprintf("using secret %s needs the user's approval, but this run is non-interactive", n)
		}
		reason := fmt.Sprintf("use secret %s for %s (the model does not see the value)", n, target)
		ask := act
		ask.Summary = "secret " + n + " → " + target
		req := ApprovalRequest{ID: store.NewID("apr"), SessionID: a.sess.ID, Action: ask, Reason: reason, Secret: n, Target: target}
		a.emit("approval_request", map[string]any{"id": req.ID, "action": ask, "reason": reason, "secret": n, "target": target})
		ans, err := a.deps.Approver.Approve(ctx, req)
		ok := err == nil && (ans == ApproveOnce || ans == ApproveAlways)
		decision, why := policy.Allow, "approved by user"
		if !ok {
			decision, why = policy.Deny, "denied by user"
		}
		a.emit("approval", map[string]any{"id": req.ID, "decision": decision, "reason": why})
		// No record, no secret: a use that cannot be audited does not happen.
		if _, err := a.deps.Store.Audit(context.Background(), store.AuditRecord{SessionID: a.sess.ID, Tool: tool, Kind: "secret",
			Summary: ask.Summary, Decision: string(decision), Reason: why, DecidedBy: "user"}); err != nil {
			a.emit("warning", map[string]any{"message": "the audit log could not be written, so secret " + n + " was not used: " + err.Error()})
			return nil, nil, fmt.Sprintf("secret %s was not used: the audit log could not be written (%v)", n, err)
		}
		if !ok {
			return nil, nil, fmt.Sprintf("the user did not allow secret %s for %s", n, target)
		}
		if a.secretGrants == nil {
			a.secretGrants = map[string]bool{}
		}
		a.secretGrants[key] = true
	}

	var env []string
	out := secretRef.ReplaceAllStringFunc(string(args), func(m string) string {
		n := secretRef.FindStringSubmatch(m)[1]
		v := all[n]
		a.redact.Add(v)
		if tool == "run_shell" {
			// Shell commands get the value through the environment, so it is
			// neither parsed by the shell nor visible in the process list.
			name := "KITE_SECRET_" + strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(n))
			env = append(env, name+"="+v)
			return sandbox.EnvRef(name)
		}
		b, _ := json.Marshal(v)
		return string(b[1 : len(b)-1]) // JSON-escaped, without the quotes
	})
	for _, n := range names {
		a.warnIf(a.deps.Store.RecordSecretUse(context.Background(), n, a.sess.ID, tool, target), "record the use of secret "+n)
		a.emit("secret_use", map[string]any{"name": n, "tool": tool, "target": target})
	}
	return json.RawMessage(out), env, ""
}

// leakCheck looks at what a side-effecting call would write or send. A vault
// value written in the clear is refused outright; a string that looks like a
// credential going into a file returns a question for the user.
func (a *Agent) leakCheck(act policy.Action, args json.RawMessage) (deny, ask string) {
	if act.Kind == policy.KindRead || act.Kind == policy.KindMeta {
		return "", ""
	}
	var texts []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			texts = append(texts, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	var parsed any
	if json.Unmarshal(args, &parsed) != nil {
		return "", ""
	}
	walk(parsed)
	if a.deps.Vault != nil {
		if all, err := a.deps.Vault.All(); err == nil {
			for name, v := range all {
				if len(v) < 8 {
					continue
				}
				for _, t := range texts {
					if strings.Contains(t, v) {
						return fmt.Sprintf("this would put the value of secret %s in the clear; secrets stay in the vault. Reference it as {{secret:%s}} in http_request or run_shell instead", name, name), ""
					}
				}
			}
		}
	}
	if act.Kind != policy.KindWrite {
		return "", ""
	}
	for _, t := range texts {
		for _, k := range keyShapes {
			if k.re.MatchString(t) {
				return "", "this writes what looks like " + k.name + " into a file"
			}
		}
	}
	return "", ""
}

// askUser backs the ask_user tool: one question, answered on the approval channel.
func (a *Agent) askUser(ctx context.Context, question string, options []string) (string, error) {
	if a.deps.Approver == nil || a.opts.Subagent {
		return "", errors.New("nobody is there to answer: this run is non-interactive. Decide yourself and state the assumption in your final answer")
	}
	req := ApprovalRequest{ID: store.NewID("ask"), SessionID: a.sess.ID, Reason: question, Question: question, Options: options,
		Action: policy.Action{Tool: "ask_user", Kind: policy.KindMeta, Summary: question}}
	a.emit("approval_request", map[string]any{"id": req.ID, "question": question, "options": options, "reason": question})
	ans, err := a.deps.Approver.Approve(ctx, req)
	if err != nil {
		a.emit("approval", map[string]any{"id": req.ID, "decision": "deny", "reason": err.Error()})
		return "", err
	}
	text, ok := AnswerText(ans)
	if !ok {
		a.emit("approval", map[string]any{"id": req.ID, "decision": "deny", "reason": "the user did not answer"})
		return "", errors.New("the user declined to answer; decide yourself and state the assumption")
	}
	a.emit("approval", map[string]any{"id": req.ID, "decision": "answer", "answer": text})
	return text, nil
}

const answerPrefix = "answer:"

// Answer wraps free text as the reply to a question request.
func Answer(text string) Approval { return Approval(answerPrefix + text) }

// AnswerText unwraps the reply to a question request.
func AnswerText(a Approval) (string, bool) {
	s := string(a)
	if !strings.HasPrefix(s, answerPrefix) || strings.TrimSpace(s[len(answerPrefix):]) == "" {
		return "", false
	}
	return strings.TrimSpace(s[len(answerPrefix):]), true
}
