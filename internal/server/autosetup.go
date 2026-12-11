package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/devmoos/kite/internal/config"
	"github.com/devmoos/kite/internal/vault"
)

// ---------- automatic setup: paste a key, Kite does the rest ----------
//
// A pasted API key is matched to its provider by its shape and then by
// asking that provider for its model list. The list is kept as a catalog
// with what each model is for, its context window and prices, and the best
// fitting models are set up for the agent's tiers.

// knownProvider is a provider Kite can recognize a key for.
type knownProvider struct {
	Name    string
	Label   string
	BaseURL string
	KeyPage string
	// Prefixes a key of this provider starts with. A prefix listed here for
	// only this provider sends the key to it alone.
	Prefixes []string
	// Pattern matches a key with no telling prefix.
	Pattern *regexp.Regexp
	// ProbeHeaders replace the bearer header when listing models.
	ProbeHeaders func(key string) map[string]string
	// VerifyPath is asked with the key when the model list is public, as
	// OpenRouter's is: only a valid key gets a 2xx there. A path is taken
	// from BaseURL; a full address is asked as it is.
	VerifyPath string
	// Local marks a server on the person's own computer that needs no key:
	// the models picked from it also lead the local tier.
	Local bool
}

var knownProviders = []knownProvider{
	{Name: "openrouter", Label: "OpenRouter", BaseURL: "https://openrouter.ai/api/v1", KeyPage: "https://openrouter.ai/keys", Prefixes: []string{"sk-or-"}, VerifyPath: "/key"},
	{Name: "anthropic", Label: "Anthropic", BaseURL: "https://api.anthropic.com/v1", KeyPage: "https://console.anthropic.com/settings/keys", Prefixes: []string{"sk-ant-"},
		ProbeHeaders: func(key string) map[string]string {
			return map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01"}
		}},
	{Name: "groq", Label: "Groq", BaseURL: "https://api.groq.com/openai/v1", KeyPage: "https://console.groq.com/keys", Prefixes: []string{"gsk_"}},
	{Name: "xai", Label: "xAI", BaseURL: "https://api.x.ai/v1", KeyPage: "https://console.x.ai", Prefixes: []string{"xai-"}},
	{Name: "gemini", Label: "Google Gemini", BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", KeyPage: "https://aistudio.google.com/apikey", Prefixes: []string{"AIza"}},
	{Name: "nvidia", Label: "NVIDIA", BaseURL: "https://integrate.api.nvidia.com/v1", KeyPage: "https://build.nvidia.com", Prefixes: []string{"nvapi-"}},
	{Name: "cerebras", Label: "Cerebras", BaseURL: "https://api.cerebras.ai/v1", KeyPage: "https://cloud.cerebras.ai", Prefixes: []string{"csk-"}},
	{Name: "fireworks", Label: "Fireworks", BaseURL: "https://api.fireworks.ai/inference/v1", KeyPage: "https://fireworks.ai/account/api-keys", Prefixes: []string{"fw_"}},
	{Name: "openai", Label: "OpenAI", BaseURL: "https://api.openai.com/v1", KeyPage: "https://platform.openai.com/api-keys", Prefixes: []string{"sk-proj-", "sk-svcacct-", "sk-admin-", "sk-"}},
	{Name: "deepseek", Label: "DeepSeek", BaseURL: "https://api.deepseek.com/v1", KeyPage: "https://platform.deepseek.com/api_keys", Prefixes: []string{"sk-"}},
	{Name: "kimi", Label: "Moonshot Kimi", BaseURL: "https://api.moonshot.ai/v1", KeyPage: "https://platform.moonshot.ai/console/api-keys", Prefixes: []string{"sk-"}},
	{Name: "qwen", Label: "Alibaba Qwen", BaseURL: "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", KeyPage: "https://modelstudio.console.alibabacloud.com/", Prefixes: []string{"sk-"}},
	// OpenCode Go, the subscription: its model list is public, so a key is
	// proven on the usage endpoint, which answers 401 to anything else.
	{Name: "opencode-go", Label: "OpenCode Go", BaseURL: "https://opencode.ai/inference/go/openai/v1", KeyPage: "https://opencode.ai/console/go", Prefixes: []string{"sk-"}, VerifyPath: "https://opencode.ai/inference/go/v1/usage"},
	{Name: "opencode", Label: "OpenCode Zen", BaseURL: "https://opencode.ai/zen/v1", KeyPage: "https://opencode.ai/auth", Prefixes: []string{"sk-"}},
	{Name: "glm", Label: "Z.ai GLM", BaseURL: "https://api.z.ai/api/paas/v4", KeyPage: "https://z.ai/manage-apikey/apikey-list", Pattern: regexp.MustCompile(`^[0-9a-f]{32}\.[A-Za-z0-9]{16}$`)},
	{Name: "mistral", Label: "Mistral", BaseURL: "https://api.mistral.ai/v1", KeyPage: "https://console.mistral.ai/api-keys", Pattern: regexp.MustCompile(`^[A-Za-z0-9]{32}$`)},
	{Name: "together", Label: "Together AI", BaseURL: "https://api.together.xyz/v1", KeyPage: "https://api.together.ai/settings/api-keys", Pattern: regexp.MustCompile(`^(tgp_v1_[A-Za-z0-9_\-]{20,}|[0-9a-f]{64})$`)},
}

func knownProviderByName(name string) *knownProvider {
	for i := range knownProviders {
		if knownProviders[i].Name == name {
			return &knownProviders[i]
		}
	}
	return nil
}

// keyCandidates are the providers a key may belong to, most likely first.
// The key is only ever sent to these.
func keyCandidates(key string) []knownProvider {
	best := 0
	var byPrefix []knownProvider
	for _, p := range knownProviders {
		for _, pre := range p.Prefixes {
			if strings.HasPrefix(key, pre) {
				if len(pre) > best {
					best, byPrefix = len(pre), nil
				}
				if len(pre) == best {
					byPrefix = append(byPrefix, p)
				}
				break
			}
		}
	}
	if len(byPrefix) > 0 {
		return byPrefix
	}
	var out []knownProvider
	for _, p := range knownProviders {
		if p.Pattern != nil && p.Pattern.MatchString(key) {
			out = append(out, p)
		}
	}
	return out
}

// CatalogModel is one model a provider serves, with what Kite knows of it.
type CatalogModel struct {
	ID            string   `json:"id"`
	Name          string   `json:"name,omitempty"`
	Description   string   `json:"description"`
	Tags          []string `json:"tags"`
	ContextWindow int      `json:"context_window"`
	// ContextKnown is false when the window is Kite's estimate.
	ContextKnown bool    `json:"context_known"`
	MaxOutput    int     `json:"max_output,omitempty"`
	InputUSD     float64 `json:"input_usd"`
	OutputUSD    float64 `json:"output_usd"`
	CachedUSD    float64 `json:"cached_usd,omitempty"`
	PriceKnown   bool    `json:"price_known"`
	Tools        *bool   `json:"tools,omitempty"`
	Created      int64   `json:"created,omitempty"`
	// Alias is the model's name in Kite's config when it is set up.
	Alias string `json:"alias,omitempty"`
}

// Catalog is the scanned model list of one provider.
type Catalog struct {
	Provider  string         `json:"provider"`
	Label     string         `json:"label"`
	ScannedAt time.Time      `json:"scanned_at"`
	Skipped   int            `json:"skipped"` // embedding, image, audio and other non-chat models
	Models    []CatalogModel `json:"models"`
}

// rawModel holds the fields providers put in their model lists.
type rawModel struct {
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	DisplayName      string          `json:"display_name"`
	Description      string          `json:"description"`
	Type             string          `json:"type"`
	Created          json.Number     `json:"created"`
	ContextLength    json.Number     `json:"context_length"`
	ContextWindow    json.Number     `json:"context_window"`
	MaxContextLength json.Number     `json:"max_context_length"`
	MaxModelLen      json.Number     `json:"max_model_len"`
	MaxTokens        json.Number     `json:"max_tokens"`
	Pricing          json.RawMessage `json:"pricing"`
	TopProvider      struct {
		ContextLength       json.Number `json:"context_length"`
		MaxCompletionTokens json.Number `json:"max_completion_tokens"`
	} `json:"top_provider"`
	SupportedParameters []string `json:"supported_parameters"`
	Architecture        struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	Capabilities struct {
		CompletionChat  *bool `json:"completion_chat"`
		FunctionCalling *bool `json:"function_calling"`
		Vision          *bool `json:"vision"`
		Tools           *struct {
			Supported *bool `json:"supported"`
		} `json:"tools"`
	} `json:"capabilities"`
	// OpenCode's lists: limits, modalities and prices per million tokens
	Limit struct {
		Context json.Number `json:"context"`
		Output  json.Number `json:"output"`
	} `json:"limit"`
	Modalities struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Cost struct {
		Text struct {
			Input struct {
				Price *float64 `json:"price"`
				Cache struct {
					Read float64 `json:"read"`
				} `json:"cache"`
			} `json:"input"`
			Output struct {
				Price *float64 `json:"price"`
			} `json:"output"`
		} `json:"text"`
	} `json:"cost"`
}

func num(n json.Number) float64 {
	f, _ := strconv.ParseFloat(string(n), 64)
	return f
}

// fetchModels lists a provider's models with a key. Messages never carry
// the key.
func fetchModels(ctx context.Context, base string, headers map[string]string) ([]rawModel, int, string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/models", nil)
	if err != nil {
		return nil, 0, "the address is not valid"
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ne interface{ Timeout() bool }
		if errors.As(err, &ne) && ne.Timeout() {
			return nil, 0, "no answer from " + req.URL.Host + " in time. Is the server running and reachable from this computer?"
		}
		return nil, 0, "nothing answers at " + req.URL.Host + ". Is the server running? (Ollama: start it; another computer: check the IP, the port and its firewall.)"
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil, resp.StatusCode, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, resp.StatusCode, "the model list could not be read"
	}
	var list struct {
		Data   []rawModel `json:"data"`
		Models []rawModel `json:"models"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		// Together answers with a bare array
		var arr []rawModel
		if json.Unmarshal(data, &arr) != nil {
			return nil, resp.StatusCode, "the answer is not a model list"
		}
		list.Data = arr
	}
	if list.Data == nil {
		list.Data = list.Models
	}
	return list.Data, resp.StatusCode, ""
}

func probeHeaders(p knownProvider, key string) map[string]string {
	if p.ProbeHeaders != nil {
		return p.ProbeHeaders(key)
	}
	return map[string]string{"Authorization": "Bearer " + key}
}

// keyAccepted makes sure a key, not a public list, opened the model list:
// a provider that answers without a key must accept it at VerifyPath.
func keyAccepted(ctx context.Context, p knownProvider, key string) bool {
	if _, code, _ := fetchModels(ctx, p.BaseURL, nil); code < 200 || code >= 300 {
		return true // the list needs a key, and this one opened it
	}
	if p.VerifyPath == "" {
		return false // anyone can list the models: this proves nothing
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	verify := strings.TrimRight(p.BaseURL, "/") + p.VerifyPath
	if strings.Contains(p.VerifyPath, "://") {
		verify = p.VerifyPath
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, verify, nil)
	if err != nil {
		return false
	}
	for k, v := range probeHeaders(p, key) {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

// detectProvider finds the provider that accepts a key, trying the likely
// ones at once.
func detectProvider(ctx context.Context, key string) (*knownProvider, []rawModel, error) {
	cands := keyCandidates(key)
	if len(cands) == 0 {
		return nil, nil, errors.New("this does not look like a key of a provider Kite knows. Add the provider with its address instead")
	}
	type result struct {
		models []rawModel
		ok     bool
	}
	results := make([]result, len(cands))
	var wg sync.WaitGroup
	for i, p := range cands {
		wg.Add(1)
		go func(i int, p knownProvider) {
			defer wg.Done()
			models, code, _ := fetchModels(ctx, p.BaseURL, probeHeaders(p, key))
			ok := code >= 200 && code < 300
			if ok {
				ok = keyAccepted(ctx, p, key)
			}
			results[i] = result{models: models, ok: ok}
		}(i, p)
	}
	wg.Wait()
	for i, r := range results {
		if r.ok {
			p := cands[i]
			return &p, r.models, nil
		}
	}
	names := make([]string, len(cands))
	for i, p := range cands {
		names[i] = p.Label
	}
	return nil, nil, fmt.Errorf("no provider accepted this key (tried %s). Check that it is complete and still active", strings.Join(names, ", "))
}

var notChat = regexp.MustCompile(`(?i)(embed|whisper|tts|transcri|dall-e|image|imagen|sora|moderation|rerank|audio|speech|realtime|search-preview|davinci|babbage|guard|ocr|veo|lyria|aqa|computer-use)`)

// knowledge holds what Kite knows of model families when a provider's list
// says little: what the model is for and its usual context window.
var knowledge = []struct {
	re   *regexp.Regexp
	desc string
	tags []string
	ctx  int
}{
	{regexp.MustCompile(`(?i)claude.*opus`), "Anthropic's strongest model: hard coding, long agent runs, careful reasoning.", []string{"strong", "coding", "reasoning", "vision"}, 200000},
	{regexp.MustCompile(`(?i)claude.*sonnet`), "Anthropic's balanced model: very good at code and agent work, faster and cheaper than Opus.", []string{"coding", "reasoning", "vision"}, 200000},
	{regexp.MustCompile(`(?i)claude.*haiku`), "Anthropic's fast, low-cost model for quick steps and questions.", []string{"fast", "vision"}, 200000},
	{regexp.MustCompile(`(?i)gpt-5.*(nano)`), "OpenAI's smallest GPT-5 model: very fast and cheap.", []string{"fast"}, 400000},
	{regexp.MustCompile(`(?i)gpt-5.*(mini)`), "OpenAI's small GPT-5 model: fast and cheap, still good at code.", []string{"fast", "coding"}, 400000},
	{regexp.MustCompile(`(?i)gpt-5.*codex`), "OpenAI's GPT-5 tuned for coding agents.", []string{"strong", "coding", "reasoning"}, 400000},
	{regexp.MustCompile(`(?i)gpt-5`), "OpenAI's flagship model: strong at code and reasoning.", []string{"strong", "coding", "reasoning", "vision"}, 400000},
	{regexp.MustCompile(`(?i)gpt-4\.1-(mini|nano)`), "Small GPT-4.1: fast and cheap with a very long context.", []string{"fast", "long context"}, 1047576},
	{regexp.MustCompile(`(?i)gpt-4\.1`), "GPT-4.1: good at following instructions and code, very long context.", []string{"coding", "long context", "vision"}, 1047576},
	{regexp.MustCompile(`(?i)gpt-4o-mini`), "GPT-4o mini: fast and cheap general model.", []string{"fast", "vision"}, 128000},
	{regexp.MustCompile(`(?i)gpt-4o`), "GPT-4o: general model with images.", []string{"vision"}, 128000},
	{regexp.MustCompile(`(?i)(^|/)o[134](-mini|-pro)?($|-)`), "OpenAI reasoning model: thinks before it answers, for hard problems.", []string{"reasoning", "strong"}, 200000},
	{regexp.MustCompile(`(?i)gpt-oss`), "OpenAI's open-weight model: good reasoning at a low price.", []string{"reasoning", "fast"}, 131072},
	{regexp.MustCompile(`(?i)gemini.*pro`), "Google's strongest Gemini: reasoning and code over a very long context.", []string{"strong", "coding", "reasoning", "long context", "vision"}, 1048576},
	{regexp.MustCompile(`(?i)gemini.*flash-lite`), "Google's cheapest Gemini, for simple quick steps.", []string{"fast", "long context"}, 1048576},
	{regexp.MustCompile(`(?i)gemini.*flash`), "Google's fast Gemini: cheap, long context, good all-rounder.", []string{"fast", "long context", "vision"}, 1048576},
	{regexp.MustCompile(`(?i)gemma`), "Google's open model, small and fast.", []string{"fast"}, 128000},
	{regexp.MustCompile(`(?i)deepseek.*(reasoner|r1)`), "DeepSeek's reasoning model: thinks step by step, cheap for its strength.", []string{"reasoning", "strong", "coding"}, 128000},
	{regexp.MustCompile(`(?i)deepseek.*(coder)`), "DeepSeek's coding model.", []string{"coding"}, 128000},
	{regexp.MustCompile(`(?i)deepseek`), "DeepSeek's chat model: strong at code for a very low price.", []string{"coding", "fast"}, 128000},
	{regexp.MustCompile(`(?i)kimi|moonshot`), "Moonshot Kimi: strong agentic coding with a long context.", []string{"coding", "strong", "long context"}, 256000},
	{regexp.MustCompile(`(?i)glm.*(air|flash)`), "Z.ai GLM, the light version: fast and cheap.", []string{"fast", "coding"}, 128000},
	{regexp.MustCompile(`(?i)glm-?4\.[6-9]|glm-?5`), "Z.ai GLM: strong at agentic coding and tool use.", []string{"coding", "strong"}, 200000},
	{regexp.MustCompile(`(?i)glm`), "Z.ai GLM: general and coding model.", []string{"coding"}, 128000},
	{regexp.MustCompile(`(?i)qwen.*coder.*(flash|turbo)`), "Qwen coder, the fast version.", []string{"coding", "fast"}, 1000000},
	{regexp.MustCompile(`(?i)qwen.*coder`), "Alibaba's Qwen coder: made for coding agents, long context.", []string{"coding", "strong", "long context"}, 262144},
	{regexp.MustCompile(`(?i)qwen.*(max)`), "Alibaba's strongest Qwen.", []string{"strong", "reasoning"}, 262144},
	{regexp.MustCompile(`(?i)qwen.*(flash|turbo)`), "Fast, cheap Qwen for quick steps.", []string{"fast", "long context"}, 1000000},
	{regexp.MustCompile(`(?i)qwq|qwen.*thinking`), "Qwen reasoning model.", []string{"reasoning"}, 131072},
	{regexp.MustCompile(`(?i)qwen.*vl`), "Qwen with images.", []string{"vision"}, 131072},
	{regexp.MustCompile(`(?i)qwen`), "Alibaba Qwen: general model, good at code.", []string{"coding"}, 131072},
	{regexp.MustCompile(`(?i)grok.*(code)`), "xAI Grok tuned for fast agentic coding.", []string{"coding", "fast"}, 256000},
	{regexp.MustCompile(`(?i)grok.*mini`), "xAI's small Grok: fast and cheap reasoning.", []string{"fast", "reasoning"}, 131072},
	{regexp.MustCompile(`(?i)grok-?4`), "xAI Grok 4: strong reasoning.", []string{"strong", "reasoning"}, 256000},
	{regexp.MustCompile(`(?i)grok`), "xAI Grok: general model.", nil, 131072},
	{regexp.MustCompile(`(?i)codestral|devstral`), "Mistral's coding model.", []string{"coding"}, 128000},
	{regexp.MustCompile(`(?i)mistral-large|magistral`), "Mistral's strongest model.", []string{"strong", "reasoning"}, 128000},
	{regexp.MustCompile(`(?i)mistral-(small|tiny)|ministral`), "Mistral's small model: fast and cheap.", []string{"fast"}, 128000},
	{regexp.MustCompile(`(?i)mistral|mixtral|pixtral`), "Mistral general model.", nil, 32768},
	{regexp.MustCompile(`(?i)llama.*(405b|maverick)`), "Meta Llama, the largest version: strong open model.", []string{"strong"}, 128000},
	{regexp.MustCompile(`(?i)llama.*(70b|scout)`), "Meta Llama 70B class: good open all-rounder.", nil, 128000},
	{regexp.MustCompile(`(?i)llama.*(1b|3b|8b)`), "Small Meta Llama: very fast and cheap, for simple steps.", []string{"fast"}, 128000},
	{regexp.MustCompile(`(?i)llama`), "Meta Llama open model.", nil, 128000},
	{regexp.MustCompile(`(?i)minimax`), "MiniMax: agentic coding model with a long context.", []string{"coding", "long context"}, 200000},
	{regexp.MustCompile(`(?i)phi-?\d`), "Microsoft Phi: small and fast.", []string{"fast"}, 128000},
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func hasTag(tags []string, t string) bool {
	for _, x := range tags {
		if x == t {
			return true
		}
	}
	return false
}

func addTag(tags []string, t string) []string {
	if hasTag(tags, t) {
		return tags
	}
	return append(tags, t)
}

// describe turns a provider's list entry into a catalog entry. ok is false
// for models that cannot chat (embeddings, images, audio).
func describe(r rawModel) (CatalogModel, bool) {
	id := strings.TrimPrefix(strings.TrimSpace(r.ID), "models/")
	if id == "" {
		return CatalogModel{}, false
	}
	if notChat.MatchString(id) || (r.Type != "" && r.Type != "chat" && r.Type != "model" && r.Type != "language") {
		return CatalogModel{}, false
	}
	if c := r.Capabilities.CompletionChat; c != nil && !*c {
		return CatalogModel{}, false
	}
	if outs := r.Architecture.OutputModalities; len(outs) > 0 && !contains(outs, "text") {
		return CatalogModel{}, false
	}
	if outs := r.Modalities.Output; len(outs) > 0 && !contains(outs, "text") {
		return CatalogModel{}, false
	}
	m := CatalogModel{ID: id, Name: r.Name, Created: int64(num(r.Created))}
	if m.Name == "" {
		m.Name = r.DisplayName
	}
	for _, n := range []json.Number{r.ContextLength, r.ContextWindow, r.MaxContextLength, r.MaxModelLen, r.TopProvider.ContextLength, r.Limit.Context} {
		if v := int(num(n)); v > 0 {
			m.ContextWindow, m.ContextKnown = v, true
			break
		}
	}
	m.MaxOutput = int(num(r.TopProvider.MaxCompletionTokens))
	if m.MaxOutput == 0 {
		m.MaxOutput = int(num(r.Limit.Output))
	}
	m.Description = strings.TrimSpace(r.Description)
	for _, k := range knowledge {
		if k.re.MatchString(id) {
			if m.Description == "" {
				m.Description = k.desc
			}
			for _, t := range k.tags {
				m.Tags = addTag(m.Tags, t)
			}
			if m.ContextWindow == 0 {
				m.ContextWindow = k.ctx
			}
			break
		}
	}
	if m.ContextWindow == 0 {
		m.ContextWindow = 32768
	}
	if m.Description == "" {
		m.Description = "A chat model this provider serves."
	}
	// OpenRouter descriptions run to paragraphs: the first sentence is enough
	if len(m.Description) > 240 {
		cut := strings.Index(m.Description, ". ")
		if cut < 40 || cut > 240 {
			cut = 237
			for cut > 0 && m.Description[cut]&0xC0 == 0x80 {
				cut--
			}
			m.Description = m.Description[:cut] + "…"
		} else {
			m.Description = m.Description[:cut+1]
		}
	}
	if m.ContextWindow >= 500000 {
		m.Tags = addTag(m.Tags, "long context")
	}
	imageIn := false
	for _, in := range r.Modalities.Input {
		imageIn = imageIn || strings.HasPrefix(in, "image")
	}
	if imageIn || contains(r.Architecture.InputModalities, "image") || (r.Capabilities.Vision != nil && *r.Capabilities.Vision) {
		m.Tags = addTag(m.Tags, "vision")
	}
	if len(r.SupportedParameters) > 0 {
		t := contains(r.SupportedParameters, "tools")
		m.Tools = &t
	} else if r.Capabilities.FunctionCalling != nil {
		t := *r.Capabilities.FunctionCalling
		m.Tools = &t
	} else if t := r.Capabilities.Tools; t != nil && t.Supported != nil {
		v := *t.Supported
		m.Tools = &v
	}
	m.InputUSD, m.OutputUSD, m.CachedUSD, m.PriceKnown = parsePricing(r.Pricing)
	if c := r.Cost.Text; !m.PriceKnown && c.Input.Price != nil && c.Output.Price != nil {
		m.InputUSD, m.OutputUSD, m.CachedUSD, m.PriceKnown = *c.Input.Price, *c.Output.Price, c.Input.Cache.Read, true
	}
	if m.PriceKnown && m.InputUSD == 0 && m.OutputUSD == 0 {
		m.Tags = addTag(m.Tags, "free")
	}
	if m.Tags == nil {
		m.Tags = []string{}
	}
	return m, true
}

// parsePricing reads OpenRouter's per-token prices (strings) or Together's
// per-million prices, as USD per million tokens.
func parsePricing(raw json.RawMessage) (in, out, cached float64, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, 0, 0, false
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil {
		return 0, 0, 0, false
	}
	val := func(k string) (float64, bool) {
		v, found := p[k]
		if !found {
			return 0, false
		}
		var s string
		if json.Unmarshal(v, &s) == nil {
			f, err := strconv.ParseFloat(s, 64)
			return f, err == nil
		}
		var f float64
		if json.Unmarshal(v, &f) == nil {
			return f, true
		}
		return 0, false
	}
	round := func(f float64) float64 { return math.Round(f*10000) / 10000 }
	if pi, okp := val("prompt"); okp {
		po, _ := val("completion")
		pc, _ := val("input_cache_read")
		if pi < 0 || po < 0 { // "-1" marks a router model with a variable price
			return 0, 0, 0, false
		}
		return round(pi * 1e6), round(po * 1e6), round(pc * 1e6), true
	}
	if pi, okp := val("input"); okp {
		po, _ := val("output")
		return round(pi), round(po), 0, true
	}
	return 0, 0, 0, false
}

func buildCatalog(p knownProvider, raws []rawModel) *Catalog {
	c := &Catalog{Provider: p.Name, Label: p.Label, ScannedAt: time.Now().UTC(), Models: []CatalogModel{}}
	seen := map[string]bool{}
	for _, r := range raws {
		m, ok := describe(r)
		if !ok {
			c.Skipped++
			continue
		}
		if seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		c.Models = append(c.Models, m)
	}
	sort.Slice(c.Models, func(i, j int) bool { return c.Models[i].ID < c.Models[j].ID })
	return c
}

// tierPrefs are, per tier, model families in the order Kite prefers them.
var tierPrefs = map[string][]string{
	"strong":   {`claude.*opus`, `gpt-5(\.\d)?$|gpt-5(\.\d)?-(20|codex)`, `gemini.*pro`, `claude.*sonnet`, `kimi-k2|kimi.*thinking`, `glm-?4\.[6-9]|glm-?5`, `qwen3?-coder(-plus)?$|qwen3-coder-480b`, `deepseek.*(reasoner|r1|v3\.[1-9])`, `grok-?4`, `qwen.*max`, `mistral-large|magistral-medium`, `llama.*(405b|maverick)`, `gpt-oss-120b`},
	"standard": {`claude.*sonnet`, `gpt-5.*mini`, `gpt-4\.1$`, `qwen3?-coder`, `deepseek-(chat|v3)`, `kimi-k2`, `glm-?4\.[5-9]$|glm-?4\.[5-9]-`, `gemini.*flash$|gemini-2\.5-flash`, `grok-code|grok-3$`, `devstral|codestral|mistral-medium`, `llama.*70b|llama-4-scout`, `gpt-oss-120b`, `minimax`},
	"fast":     {`claude.*haiku`, `gpt-5.*nano`, `gpt-4\.1-mini`, `gpt-4o-mini`, `gemini.*flash-lite`, `gemini.*flash`, `deepseek-(chat|v3)`, `qwen.*(flash|turbo)`, `glm.*(air|flash)`, `grok.*mini|grok-code`, `mistral-small|ministral`, `gpt-oss-20b`, `llama.*(8b|scout)`},
}

// pickModels chooses a model of a catalog for each tier.
func pickModels(c *Catalog) map[string]*CatalogModel {
	usable := []*CatalogModel{}
	for i := range c.Models {
		m := &c.Models[i]
		if m.Tools != nil && !*m.Tools {
			continue // a coding agent needs tool calls
		}
		if strings.HasSuffix(m.ID, ":free") || hasTag(m.Tags, "free") && c.Provider == "openrouter" {
			continue // rate-limited copies
		}
		if snapshot.MatchString(m.ID) && len(c.Models) > 3 {
			continue // dated snapshots and previews: the plain name follows the latest
		}
		usable = append(usable, m)
	}
	if len(usable) == 0 {
		for i := range c.Models {
			usable = append(usable, &c.Models[i])
		}
	}
	better := func(a, b *CatalogModel) bool { // a newer or shorter name wins
		if a.Created != b.Created {
			return a.Created > b.Created
		}
		if len(a.ID) != len(b.ID) {
			return len(a.ID) < len(b.ID)
		}
		return a.ID > b.ID
	}
	pick := func(tier string) *CatalogModel {
		for _, pat := range tierPrefs[tier] {
			re := regexp.MustCompile(`(?i)` + pat)
			var best *CatalogModel
			for _, m := range usable {
				if re.MatchString(m.ID) && (best == nil || better(m, best)) {
					best = m
				}
			}
			if best != nil {
				return best
			}
		}
		// unknown families: go by what the tags say
		want := map[string]string{"strong": "strong", "fast": "fast", "standard": "coding"}[tier]
		var best *CatalogModel
		for _, m := range usable {
			if hasTag(m.Tags, want) && (best == nil || better(m, best)) {
				best = m
			}
		}
		if best == nil && len(usable) > 0 {
			best = usable[0]
			for _, m := range usable {
				if better(m, best) {
					best = m
				}
			}
		}
		return best
	}
	out := map[string]*CatalogModel{}
	for _, t := range []string{"strong", "standard", "fast"} {
		if m := pick(t); m != nil {
			out[t] = m
		}
	}
	// long: the largest window among the families Kite knows, slow ones first
	var long *CatalogModel
	known := func(m *CatalogModel) bool {
		for _, pats := range tierPrefs {
			for _, pat := range pats {
				if regexp.MustCompile(`(?i)` + pat).MatchString(m.ID) {
					return true
				}
			}
		}
		return false
	}
	for _, m := range usable {
		if m.ContextWindow < 200000 || !known(m) {
			continue
		}
		if long == nil || hasTag(long.Tags, "fast") && !hasTag(m.Tags, "fast") ||
			hasTag(long.Tags, "fast") == hasTag(m.Tags, "fast") && (m.ContextWindow > long.ContextWindow || m.ContextWindow == long.ContextWindow && better(m, long)) {
			long = m
		}
	}
	if long == nil {
		long = out["standard"]
	}
	if long != nil {
		out["long"] = long
	}
	return out
}

var (
	aliasChars = regexp.MustCompile(`[^a-z0-9.\-]+`)
	snapshot   = regexp.MustCompile(`(?i)(preview|exp|beta|-\d{4}-\d{2}-\d{2}$|-\d{8}$|-\d{4}$)`)
)

func modelAlias(provider, id string) string {
	a := aliasChars.ReplaceAllString(strings.ToLower(id), "-")
	a = strings.Trim(a, "-.")
	if len(a) > 60 {
		a = strings.TrimRight(a[:60], "-.")
	}
	return provider + "-" + a
}

func (s *Server) catalogPath(provider string) string {
	return filepath.Join(s.deps.KiteDir, "catalog", provider+".json")
}

func (s *Server) saveCatalog(c *Catalog) error {
	if err := os.MkdirAll(filepath.Join(s.deps.KiteDir, "catalog"), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.catalogPath(c.Provider), data, 0o600)
}

func (s *Server) loadCatalog(provider string) (*Catalog, error) {
	data, err := os.ReadFile(s.catalogPath(provider))
	if err != nil {
		return nil, err
	}
	var c Catalog
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// markAliases fills each catalog model's alias from the config. Caller
// holds cfgMu.
func markAliases(c *Catalog, cfg *config.Config) {
	byID := map[string]string{}
	for alias, m := range cfg.Models {
		if m.Provider == c.Provider {
			if old, ok := byID[m.ID]; !ok || alias < old {
				byID[m.ID] = alias
			}
		}
	}
	for i := range c.Models {
		c.Models[i].Alias = byID[c.Models[i].ID]
	}
}

func catalogModelConfig(provider string, m *CatalogModel) config.Model {
	mc := config.Model{Provider: provider, ID: m.ID, ContextWindow: m.ContextWindow, MaxOutput: m.MaxOutput,
		Price: config.Price{Input: m.InputUSD, Output: m.OutputUSD, CachedInput: m.CachedUSD}}
	for _, t := range m.Tags {
		if t == "vision" || t == "reasoning" || t == "coding" {
			mc.Tags = append(mc.Tags, t)
		}
	}
	return mc
}

// autoResult tells the dashboard what the automatic setup did.
type autoResult struct {
	Provider   string            `json:"provider"`
	Label      string            `json:"label"`
	Found      int               `json:"found"`
	ChatModels int               `json:"chat_models"`
	Tiers      map[string]string `json:"tiers"` // tier -> alias
	Catalog    *Catalog          `json:"catalog"`
}

// applyCatalog sets the provider up in the config: the provider itself when
// it is new, and the picked models first in their tiers. Caller holds cfgMu.
func (s *Server) applyCatalog(p knownProvider, cat *Catalog, setTiers bool) (map[string]string, error) {
	c := s.deps.Config
	providers := make(map[string]config.Provider, len(c.Providers)+1)
	for k, v := range c.Providers {
		providers[k] = v
	}
	if _, ok := providers[p.Name]; !ok {
		providers[p.Name] = config.Provider{BaseURL: p.BaseURL, Local: p.Local}
	}
	models := make(map[string]config.Model, len(c.Models)+4)
	for k, v := range c.Models {
		models[k] = v
	}
	tiers := make(map[string][]string, len(c.Tiers))
	for k, v := range c.Tiers {
		tiers[k] = append([]string(nil), v...)
	}
	picked := map[string]string{}
	if setTiers || p.Local {
		next := config.Config{Models: models}
		markAliases(cat, &next)
		for tier, m := range pickModels(cat) {
			alias := m.Alias
			if alias == "" {
				alias = modelAlias(p.Name, m.ID)
				models[alias] = catalogModelConfig(p.Name, m)
				m.Alias = alias
			}
			picked[tier] = alias
			if !setTiers {
				continue
			}
			rest := []string{alias}
			for _, n := range tiers[tier] {
				if n != alias {
					rest = append(rest, n)
				}
			}
			tiers[tier] = rest
		}
		if p.Local {
			// the local tier: the strongest pick first, each model once
			rest := []string{}
			for _, tier := range []string{"strong", "standard", "fast", "long"} {
				if a := picked[tier]; a != "" && !contains(rest, a) {
					rest = append(rest, a)
				}
			}
			for _, n := range tiers["local"] {
				if !contains(rest, n) {
					rest = append(rest, n)
				}
			}
			tiers["local"] = rest
		}
	}
	next := *c
	next.Providers, next.Models, next.Tiers = providers, models, tiers
	if err := next.Validate(); err != nil {
		return nil, err
	}
	c.Providers, c.Models, c.Tiers = providers, models, tiers
	if err := c.Save(); err != nil {
		return nil, err
	}
	markAliases(cat, c)
	return picked, nil
}

// autoSetup takes any API key, finds its provider, scans its models and
// sets the best of them up for the agent.
func (s *Server) autoSetup(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) || !s.setupVault(w) {
		return
	}
	var req struct {
		Key string `json:"key"`
		// A provider Kite does not know: its OpenAI-compatible address and
		// a name for it. Its models are scanned from {base_url}/models.
		BaseURL string `json:"base_url"`
		Name    string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil || strings.TrimSpace(req.Key) == "" {
		writeErr(w, 400, `body must be {"key": "..."}, with "base_url" and "name" for a provider Kite does not know`)
		return
	}
	key := strings.TrimSpace(req.Key)
	custom := strings.TrimSpace(req.BaseURL) != ""
	var (
		p    *knownProvider
		raws []rawModel
		err  error
	)
	if custom {
		p, raws, err = customProvider(r.Context(), req.BaseURL, req.Name, key)
	} else {
		p, raws, err = detectProvider(r.Context(), key)
	}
	if err != nil {
		// unknown: the dashboard then asks for the provider's address
		writeJSON(w, 422, map[string]any{"error": err.Error(), "unknown": !custom})
		return
	}
	cat := buildCatalog(*p, raws)
	if len(cat.Models) == 0 {
		writeErr(w, 422, p.Label+" accepted the key but offers no chat models to it")
		return
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	// a provider of the same address that is already set up keeps its name;
	// a different provider under the same name is left alone
	rename := func(name string) {
		cp2 := *p
		cp2.Name = name
		p = &cp2
		cat.Provider = name
	}
	if cp, ok := s.deps.Config.Providers[p.Name]; ok && strings.TrimRight(cp.BaseURL, "/") != p.BaseURL {
		rename(p.Name + "-auto")
	}
	for name, cp := range s.deps.Config.Providers {
		if strings.TrimRight(cp.BaseURL, "/") == p.BaseURL && name != p.Name {
			rename(name)
		}
	}
	if err := s.deps.Vault.Set(vault.ProviderSecret(p.Name), key); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	picked, err := s.applyCatalog(*p, cat, true)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if err := s.saveCatalog(cat); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, autoResult{Provider: p.Name, Label: p.Label, Found: len(raws), ChatModels: len(cat.Models), Tiers: picked, Catalog: cat})
}

// customProvider is a provider given by its address: the key must open its
// model list. The address of a provider Kite knows sets up that provider.
func customProvider(ctx context.Context, rawBase, name, key string) (*knownProvider, []rawModel, error) {
	base, err := normalizeBaseURL(rawBase)
	if err != nil {
		return nil, nil, err
	}
	p := knownProvider{BaseURL: base}
	for _, kp := range knownProviders {
		if strings.TrimRight(kp.BaseURL, "/") == base {
			p = kp
		}
	}
	if p.Name == "" {
		p.Label = strings.TrimSpace(name)
		p.Name = customProviderName(p.Label, base)
		if p.Label == "" {
			p.Label = p.Name
		}
	}
	raws, code, msg := fetchModels(ctx, base, probeHeaders(p, key))
	if msg != "" {
		if code == 401 || code == 403 {
			return nil, nil, fmt.Errorf("%s refused the key (%s)", p.Label, msg)
		}
		return nil, nil, fmt.Errorf("%s: %s. Is it an OpenAI-compatible address, usually ending in /v1?", p.Label, msg)
	}
	return &p, raws, nil
}

var nameChars = regexp.MustCompile(`[^a-z0-9]+`)

// customProviderName makes a config name from what the person typed, or
// from the address: "My Lab" -> "my-lab", https://api.example.com/v1 -> "example".
func customProviderName(label, base string) string {
	n := strings.Trim(nameChars.ReplaceAllString(strings.ToLower(label), "-"), "-")
	if n == "" {
		if u, err := url.Parse(base); err == nil {
			parts := strings.Split(strings.TrimPrefix(u.Hostname(), "api."), ".")
			if len(parts) > 1 {
				parts = parts[:len(parts)-1]
			}
			n = strings.Trim(nameChars.ReplaceAllString(strings.ToLower(parts[len(parts)-1]), "-"), "-")
		}
	}
	if len(n) > 32 {
		n = strings.TrimRight(n[:32], "-")
	}
	if !providerName.MatchString(n) {
		n = "custom"
	}
	return n
}

// scanProvider lists a set-up provider's models again with its stored key.
func (s *Server) scanProvider(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	name := r.PathValue("name")
	cfgMu.Lock()
	cp, ok := s.deps.Config.Providers[name]
	cfgMu.Unlock()
	if !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	key, _, _ := vault.NewCredentials(s.deps.Config, s.deps.Vault).Key(name)
	p := knownProvider{Name: name, Label: name, BaseURL: strings.TrimRight(cp.BaseURL, "/")}
	if kp := knownProviderByName(name); kp != nil && strings.TrimRight(kp.BaseURL, "/") == p.BaseURL {
		p = *kp
	}
	headers := map[string]string{}
	if key != "" {
		headers = probeHeaders(p, key)
	}
	raws, code, msg := fetchModels(r.Context(), p.BaseURL, headers)
	if msg != "" {
		if code == 401 || code == 403 {
			msg = "the provider refused the key (" + msg + ")"
		}
		writeErr(w, 502, msg)
		return
	}
	cat := buildCatalog(p, raws)
	cfgMu.Lock()
	markAliases(cat, s.deps.Config)
	cfgMu.Unlock()
	if err := s.saveCatalog(cat); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, cat)
}

// providerModels returns a provider's last scan, with which models are set up.
func (s *Server) providerModels(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !providerName.MatchString(name) {
		writeErr(w, 404, "no such provider")
		return
	}
	cat, err := s.loadCatalog(name)
	if err != nil {
		writeErr(w, 404, "not scanned yet")
		return
	}
	cfgMu.Lock()
	markAliases(cat, s.deps.Config)
	cfgMu.Unlock()
	writeJSON(w, 200, cat)
}

// toggleProviderModel sets a scanned model up for the agent, or removes it
// from the config and every tier.
func (s *Server) toggleProviderModel(w http.ResponseWriter, r *http.Request) {
	if !s.setupLocal(w, r) {
		return
	}
	name := r.PathValue("name")
	var req struct {
		ID   string `json:"id"`
		Use  bool   `json:"use"`
		Tier string `json:"tier"` // optional: also put it first in this tier
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384)).Decode(&req); err != nil || req.ID == "" {
		writeErr(w, 400, `body must be {"id": "...", "use": true|false}`)
		return
	}
	if req.Tier != "" && !contains([]string{"fast", "standard", "strong", "long", "local"}, req.Tier) {
		writeErr(w, 400, "tier must be fast, standard, strong, long or local")
		return
	}
	if !providerName.MatchString(name) {
		writeErr(w, 404, "no such provider")
		return
	}
	cat, err := s.loadCatalog(name)
	if err != nil {
		writeErr(w, 404, "scan the provider first")
		return
	}
	var m *CatalogModel
	for i := range cat.Models {
		if cat.Models[i].ID == req.ID {
			m = &cat.Models[i]
		}
	}
	if m == nil {
		writeErr(w, 404, "the provider's scan has no such model")
		return
	}
	cfgMu.Lock()
	defer cfgMu.Unlock()
	c := s.deps.Config
	if _, ok := c.Providers[name]; !ok {
		writeErr(w, 404, "no such provider")
		return
	}
	models := make(map[string]config.Model, len(c.Models)+1)
	for k, v := range c.Models {
		models[k] = v
	}
	tiers := make(map[string][]string, len(c.Tiers))
	for k, v := range c.Tiers {
		tiers[k] = append([]string(nil), v...)
	}
	markAliases(cat, c)
	alias := m.Alias
	if req.Use {
		if alias == "" {
			alias = modelAlias(name, m.ID)
			models[alias] = catalogModelConfig(name, m)
		}
		if req.Tier != "" {
			rest := []string{alias}
			for _, n := range tiers[req.Tier] {
				if n != alias {
					rest = append(rest, n)
				}
			}
			tiers[req.Tier] = rest
		}
	} else if alias != "" {
		for id, mc := range models {
			if mc.Provider == name && mc.ID == m.ID {
				delete(models, id)
				for t, list := range tiers {
					kept := list[:0]
					for _, n := range list {
						if n != id {
							kept = append(kept, n)
						}
					}
					tiers[t] = kept
				}
			}
		}
		alias = ""
	}
	next := *c
	next.Models, next.Tiers = models, tiers
	if err := next.Validate(); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	c.Models, c.Tiers = models, tiers
	if err := c.Save(); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "alias": alias})
}
