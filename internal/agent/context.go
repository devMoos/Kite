package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/llm"
)

// Context engine.
//
// Kite never sends the whole raw history when it does not have to:
//   - Observation masking: tool outputs older than the most recent few are
//     replaced by a short reference (head of the output + size). The masking is
//     a pure function of position, so the already-masked prefix stays
//     byte-identical between calls and keeps hitting the provider's prompt cache.
//   - Compaction: when the conversation approaches the model's context window,
//     older turns are summarised by a cheap model and the log is rewritten.
//   - Stable prefix: the system prompt has no timestamps and tools are sorted,
//     so consecutive calls share the longest possible cached prefix.

const (
	keepRecentToolOutputs = 6
	maskThreshold         = 1200
)

// contextMessages returns the messages to send for model m.
func (a *Agent) contextMessages(m config.Model) []llm.Message {
	a.mu.Lock()
	msgs := append([]llm.Message(nil), a.messages...)
	a.mu.Unlock()
	return maskObservations(msgs, keepRecentToolOutputs, maskThreshold)
}

func maskObservations(msgs []llm.Message, keep, threshold int) []llm.Message {
	toolIdx := []int{}
	for i, m := range msgs {
		if m.Role == "tool" {
			toolIdx = append(toolIdx, i)
		}
	}
	if len(toolIdx) <= keep {
		return msgs
	}
	for _, i := range toolIdx[:len(toolIdx)-keep] {
		c := msgs[i].Content
		if len(c) <= threshold {
			continue
		}
		head := c[:400]
		if nl := strings.LastIndexByte(head, '\n'); nl > 200 {
			head = head[:nl]
		}
		msgs[i].Content = fmt.Sprintf("%s\n… [older tool output masked by Kite: %d bytes total. Re-run the tool if you need the full content.]", head, len(c))
	}
	return msgs
}

const compactPrompt = `Summarise this agent conversation so the agent can continue the task without the full history.
Keep: the user's goal and constraints, decisions made, files read or changed (with paths), commands run and their results,
errors encountered and how they were resolved, the current plan and what remains. Be factual and compact (max ~600 words).`

// maybeCompact summarises old turns when the context is getting full.
func (a *Agent) maybeCompact(ctx context.Context) {
	a.mu.Lock()
	msgs := append([]llm.Message(nil), a.messages...)
	a.mu.Unlock()
	window := a.smallestWindow()
	used := llm.EstimateMessages(maskObservations(append([]llm.Message(nil), msgs...), keepRecentToolOutputs, maskThreshold))
	if window <= 0 || float64(used) < float64(window)*a.cfg.Agent.CompactAtFrac || len(msgs) < 8 {
		return
	}
	// Keep the system prompt, the first user message and the last turns.
	// The cut point must not separate an assistant tool call from its tool results.
	cut := len(msgs) - 6
	for cut > 2 && msgs[cut].Role == "tool" {
		cut--
	}
	if cut <= 2 {
		return
	}
	var transcript strings.Builder
	for _, m := range msgs[1:cut] {
		content := m.Content
		if len(content) > 2000 {
			content = content[:2000] + "…"
		}
		fmt.Fprintf(&transcript, "[%s] %s\n", m.Role, content)
		for _, tc := range m.ToolCalls {
			args := tc.Function.Arguments
			if len(args) > 300 {
				args = args[:300] + "…"
			}
			fmt.Fprintf(&transcript, "  -> %s(%s)\n", tc.Function.Name, args)
		}
	}
	summary, err := a.auxCall(ctx, "compact", []llm.Message{
		{Role: "system", Content: compactPrompt},
		{Role: "user", Content: transcript.String()},
	}, 1500)
	if err != nil {
		a.emit("warning", map[string]any{"message": "context compaction failed: " + err.Error()})
		return
	}
	newMsgs := []llm.Message{msgs[0], {Role: "user", Content: "Summary of the earlier part of this session (compacted by Kite):\n" + summary}}
	newMsgs = append(newMsgs, msgs[cut:]...)
	a.mu.Lock()
	a.messages = newMsgs
	a.mu.Unlock()
	anys := make([]any, len(newMsgs))
	for i, m := range newMsgs {
		anys[i] = m
	}
	a.warnIf(a.deps.Store.ReplaceMessages(ctx, a.sess.ID, anys), "save the compacted conversation")
	after := llm.EstimateMessages(newMsgs)
	a.emit("compact", map[string]any{"tokens_before": used, "tokens_after": after, "messages_before": len(msgs), "messages_after": len(newMsgs)})
}

func (a *Agent) smallestWindow() int {
	if a.opts.Pin != "" {
		if m, ok := a.cfg.Models[a.opts.Pin]; ok && m.ContextWindow > 0 {
			return m.ContextWindow
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lastWindow > 0 {
		return a.lastWindow
	}
	return 64000
}
