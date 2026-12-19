// Package config loads Kite's per-user configuration.
//
// Everything Kite stores lives in one per-user directory:
//
//	Linux:   $XDG_CONFIG_HOME/kite  (usually ~/.config/kite)
//	macOS:   ~/Library/Application Support/kite
//	Windows: %AppData%\kite
//
// The directory can be overridden with the KITE_HOME environment variable.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/proof"
	"gopkg.in/yaml.v3"
)

// Provider is an OpenAI-compatible model endpoint.
type Provider struct {
	BaseURL string `yaml:"base_url"`
	// KeyEnv lists environment variables checked for an API key before the vault.
	KeyEnv []string `yaml:"key_env,omitempty"`
	// Local providers (Ollama, vLLM) need no API key and never leave the machine.
	Local bool `yaml:"local,omitempty"`
	// Headers are sent with every request. "{session}" in a value becomes the
	// session's ID.
	Headers map[string]string `yaml:"headers,omitempty"`
	// TimeoutSec bounds a single model request (default 300).
	TimeoutSec int `yaml:"timeout_sec,omitempty"`
}

// Price is USD per one million tokens.
type Price struct {
	Input       float64 `yaml:"input" json:"input"`
	CachedInput float64 `yaml:"cached_input" json:"cached_input"`
	Output      float64 `yaml:"output" json:"output"`
	// OffPeak is an optional discounted window (times in UTC, "HH:MM").
	OffPeak *PriceWindow `yaml:"off_peak,omitempty" json:"off_peak,omitempty"`
}

// PriceWindow describes time-of-day pricing.
type PriceWindow struct {
	StartUTC    string  `yaml:"start_utc" json:"start_utc"`
	EndUTC      string  `yaml:"end_utc" json:"end_utc"`
	Input       float64 `yaml:"input" json:"input"`
	CachedInput float64 `yaml:"cached_input" json:"cached_input"`
	Output      float64 `yaml:"output" json:"output"`
}

// Model maps a Kite model alias to a provider model.
type Model struct {
	Provider      string   `yaml:"provider"`
	ID            string   `yaml:"id"`
	ContextWindow int      `yaml:"context_window"`
	MaxOutput     int      `yaml:"max_output,omitempty"`
	Price         Price    `yaml:"price"`
	Tags          []string `yaml:"tags,omitempty"`
	NoTools       bool     `yaml:"no_tools,omitempty"`
}

// Budget limits spending. Zero means unlimited.
type Budget struct {
	PerTaskUSD float64 `yaml:"per_task_usd"`
	DailyUSD   float64 `yaml:"daily_usd"`
	// DowngradeAt is the fraction of a budget after which the router drops a tier.
	DowngradeAt float64 `yaml:"downgrade_at"`
}

// Policy configures the host-side policy gate.
type Policy struct {
	// Permission is the default permission mode: read-only, workspace-write, ask, full.
	Permission string `yaml:"permission"`
	// AllowCommands are command prefixes that run without asking in workspace-write mode.
	AllowCommands []string `yaml:"allow_commands"`
	// AskCommands always require approval (unless mode is full).
	AskCommands []string `yaml:"ask_commands"`
	// DenyCommands are never executed, in any mode.
	DenyCommands []string `yaml:"deny_commands"`
	// NetworkCommands need network permission.
	NetworkCommands []string `yaml:"network_commands"`
	// Network enables outbound network for tools (fetch, network commands, plugins).
	Network bool `yaml:"network"`
	// NetworkAllow is a domain allowlist for the fetch tool when network is enabled.
	// Empty means any domain.
	NetworkAllow []string `yaml:"network_allow"`
	// AllowBuildScripts lets commands that run scripts written in the project
	// (make, cmake, npm run, pnpm run, yarn run, gradle, mvn) run without
	// asking. Off by default: such a script can do anything, and the model
	// can edit it first.
	AllowBuildScripts bool `yaml:"allow_build_scripts"`
	// ProtectedPaths are glob patterns that always require approval to read or write.
	ProtectedPaths []string `yaml:"protected_paths"`
	// CommandTimeoutSec bounds every shell command.
	CommandTimeoutSec int `yaml:"command_timeout_sec"`
	// MaxOutputBytes caps tool output returned to the model.
	MaxOutputBytes int `yaml:"max_output_bytes"`
}

// AppWindow configures the desktop app.
type AppWindow struct {
	// Remote is the address of a Kite that runs on a server
	// (https://kite.example.com). With it the app opens that Kite and starts
	// nothing on this computer.
	Remote string `yaml:"remote,omitempty"`
}

// Sandbox configures optional OS-level isolation for shell commands.
type Sandbox struct {
	// Isolation: auto (default), none, bwrap (Linux), seatbelt (macOS),
	// job or strict (Windows), or container (a machine of its own for every
	// session, with Docker). auto uses what the platform offers and falls
	// back to none with a warning.
	Isolation string `yaml:"isolation"`
	// Image is the image a session's machine is made from under container
	// isolation (empty: kite-box). Memory and CPUs limit one machine, as
	// docker run takes them ("2g", "1.5"); empty: no limit.
	Image  string `yaml:"image,omitempty"`
	Memory string `yaml:"memory,omitempty"`
	CPUs   string `yaml:"cpus,omitempty"`
	// Writable extra directories inside the sandbox (e.g. build caches). ~ is expanded.
	Writable []string `yaml:"writable,omitempty"`
	// Container tunes container isolation further.
	Container Container `yaml:"container,omitempty"`
}

// Container are further settings of container isolation.
type Container struct {
	// UserNS is passed to docker run --userns ("host", or a mode of
	// Podman such as "keep-id"); empty: the daemon's default.
	UserNS string `yaml:"userns,omitempty"`
	// NoSudo starts machines with no-new-privileges: set-id programs no
	// longer raise privileges, so the agent cannot use sudo to install
	// what a task needs. Off by default because that is what machines are
	// for; turn it on where nothing has to be installed.
	NoSudo bool `yaml:"no_sudo,omitempty"`
}

// Agent tunes the orchestrator loop.
type Agent struct {
	MaxSteps      int     `yaml:"max_steps"`
	MaxRepairs    int     `yaml:"max_repairs"`
	AutoVerify    bool    `yaml:"auto_verify"`
	CompactAtFrac float64 `yaml:"compact_at_frac"`
	Temperature   float64 `yaml:"temperature"`
	// EscalateAfter consecutive failures the router moves to a stronger tier.
	EscalateAfter int `yaml:"escalate_after"`
	// SlowTTFTMs demotes a provider whose p95 time-to-first-token exceeds it (0 = 20s default).
	SlowTTFTMs int `yaml:"slow_ttft_ms,omitempty"`
}

// Proof decides whether lessons the agent learned from its own runs are
// used. Off, every lesson goes into the prompt, as before. On, a learned
// lesson is a candidate until `kite proof admit` shows on a task suite
// that it helps and breaks nothing; only admitted lessons are used. What a
// person told the agent (kite feedback, kite memory add) is always used.
type Proof struct {
	Enabled bool `yaml:"enabled"`
	// The rule of an admission. A zero field takes its default.
	MinPairs       int     `yaml:"min_pairs,omitempty"`
	MaxPairs       int     `yaml:"max_pairs,omitempty"`
	Theta1         float64 `yaml:"theta1,omitempty"`
	Alpha          float64 `yaml:"alpha,omitempty"`
	Beta           float64 `yaml:"beta,omitempty"`
	MaxRegressions int     `yaml:"max_regressions,omitempty"`
	BudgetUSD      float64 `yaml:"budget_usd,omitempty"`
	// Watch names what sets an admitted artifact aside when it changes:
	// model, project, apps, kite. Empty: model and project.
	Watch []string `yaml:"watch,omitempty"`
	// LiveFailures is how many failed runs in a row, each of which was
	// given an admitted lesson, set that lesson aside. 0: three. Negative:
	// never.
	LiveFailures int `yaml:"live_failures,omitempty"`
}

// Watched is what sets an admitted artifact aside when it changes.
func (p Proof) Watched() []string {
	if len(p.Watch) == 0 {
		return proof.DefaultWatch()
	}
	return p.Watch
}

// FailuresToSetAside is the number of failed runs in a row that set an
// admitted lesson aside, or 0 for never.
func (p Proof) FailuresToSetAside() int {
	switch {
	case p.LiveFailures < 0:
		return 0
	case p.LiveFailures == 0:
		return 3
	}
	return p.LiveFailures
}

// Rule is the admission rule: the defaults, with what the configuration
// sets in their place.
func (p Proof) Rule() proof.Rule {
	r := proof.DefaultRule()
	if p.MinPairs > 0 {
		r.MinPairs = p.MinPairs
	}
	if p.MaxPairs > 0 {
		r.MaxPairs = p.MaxPairs
	}
	if p.Theta1 != 0 {
		r.Theta1 = p.Theta1
	}
	if p.Alpha != 0 {
		r.Alpha = p.Alpha
	}
	if p.Beta != 0 {
		r.Beta = p.Beta
	}
	if p.MaxRegressions > 0 {
		r.MaxRegressions = p.MaxRegressions
	}
	if p.BudgetUSD > 0 {
		r.BudgetUSD = p.BudgetUSD
	}
	return r
}

// Server configures the HTTP API.
type Server struct {
	Addr          string `yaml:"addr"`
	RatePerMinute int    `yaml:"rate_per_minute"`
	// MaxPermission caps the permission an API client may request.
	MaxPermission string `yaml:"max_permission"`
	// WorkspaceRoots are the directories API clients may open as a workspace
	// (the directory itself or anything below it). Empty: the home directory
	// of the user running the server.
	WorkspaceRoots []string `yaml:"workspace_roots"`
	// TLSCert and TLSKey are PEM files. With both set, kite serve speaks HTTPS.
	TLSCert string `yaml:"tls_cert,omitempty"`
	TLSKey  string `yaml:"tls_key,omitempty"`
	// TrustedProxies are the addresses or CIDR ranges of reverse proxies in
	// front of the server. Only a request that arrives from one of them has
	// its X-Forwarded-For read, so limits count the real client.
	TrustedProxies []string `yaml:"trusted_proxies,omitempty"`
	// OIDC lets people sign in to the dashboard with an identity provider.
	OIDC OIDC `yaml:"oidc,omitempty"`
}

// OIDC configures sign-in with an OpenID Connect provider (authorization
// code flow with PKCE). It is on when Issuer, ClientID and RedirectURL are
// set and at least one of AllowedEmails and AllowedDomains is.
type OIDC struct {
	Issuer   string `yaml:"issuer"`
	ClientID string `yaml:"client_id"`
	// ClientSecret names the vault secret that holds the client secret
	// (never the secret itself). Empty for a public client.
	ClientSecret string `yaml:"client_secret,omitempty"`
	// RedirectURL is this server's callback as registered with the
	// provider: https://<host>/auth/oidc/callback.
	RedirectURL string `yaml:"redirect_url"`
	// Label is the text on the sign-in button.
	Label string `yaml:"label,omitempty"`
	// AllowedEmails and AllowedDomains say who may sign in.
	AllowedEmails  []string `yaml:"allowed_emails,omitempty"`
	AllowedDomains []string `yaml:"allowed_domains,omitempty"`
	// Admins get the admin role at their first sign-in; everyone else gets
	// Role (operator when empty).
	Admins []string `yaml:"admins,omitempty"`
	Role   string   `yaml:"role,omitempty"`
	// Tenant puts everyone who signs in into one tenant.
	Tenant string `yaml:"tenant,omitempty"`
	// SessionHours is how long a sign-in lasts (12 when 0).
	SessionHours int `yaml:"session_hours,omitempty"`
	// AllowUnverifiedEmail accepts an ID token without email_verified:
	// true. Only for a provider whose addresses nobody can choose freely.
	AllowUnverifiedEmail bool `yaml:"allow_unverified_email,omitempty"`
}

// Enabled reports whether sign-in is configured.
func (o OIDC) Enabled() bool {
	return o.Issuer != "" && o.ClientID != "" && o.RedirectURL != "" && (len(o.AllowedEmails) > 0 || len(o.AllowedDomains) > 0)
}

// ProxyNets parses TrustedProxies. An address without a prefix is that one
// address.
func (s Server) ProxyNets() ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, p := range s.TrustedProxies {
		p = strings.TrimSpace(p)
		if ip := net.ParseIP(p); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			p = fmt.Sprintf("%s/%d", p, bits)
		}
		_, n, err := net.ParseCIDR(p)
		if err != nil {
			return nil, fmt.Errorf("server.trusted_proxies: %q is not an address or a CIDR range", p)
		}
		out = append(out, n)
	}
	return out, nil
}

// Config is the whole user configuration.
type Config struct {
	DefaultMode string              `yaml:"default_mode"`
	Providers   map[string]Provider `yaml:"providers"`
	Models      map[string]Model    `yaml:"models"`
	// Tiers map router tiers (fast, standard, strong, long, local) to ordered model aliases.
	Tiers   map[string][]string `yaml:"tiers"`
	Budget  Budget              `yaml:"budget"`
	Policy  Policy              `yaml:"policy"`
	Sandbox Sandbox             `yaml:"sandbox"`
	Agent   Agent               `yaml:"agent"`
	Server  Server              `yaml:"server"`
	Updates Updates             `yaml:"updates"`
	// App configures the desktop app (kite app).
	App     AppWindow `yaml:"app,omitempty"`
	Plugins Plugins   `yaml:"plugins"`
	Audit   Audit     `yaml:"audit,omitempty"`
	// Proof makes what the agent learns earn its place: see Proof.
	Proof Proof `yaml:"proof,omitempty"`
	// Telemetry sends traces of runs to an OpenTelemetry collector.
	Telemetry Telemetry `yaml:"telemetry,omitempty"`
	// Tenants are groups of API keys kept apart from the installation and
	// from each other. A key gets its tenant when it is made
	// (kite keys create <name> --tenant <tenant>).
	Tenants map[string]Tenant `yaml:"tenants,omitempty"`
	// Bots are chat bots (Telegram, Discord, Slack) that start and follow
	// tasks while `kite serve` runs.
	Bots Bots `yaml:"bots,omitempty"`

	path string
}

// Tenant is what one tenant may use.
type Tenant struct {
	// WorkspaceRoots are the directories the tenant's sessions may work in.
	// A tenant without any cannot start sessions. They should not overlap
	// with server.workspace_roots or another tenant's.
	WorkspaceRoots []string `yaml:"workspace_roots"`
}

// Telemetry configures traces of runs sent to an OpenTelemetry collector.
type Telemetry struct {
	// TracesTo is the collector's OTLP/HTTP address for traces, such as
	// https://collector.example:4318/v1/traces. Empty: nothing is sent.
	TracesTo string `yaml:"traces_to,omitempty"`
	// Headers are sent with every request; "secret:<name>" is read from the
	// vault.
	Headers map[string]string `yaml:"headers,omitempty"`
	// ServiceName is the service.name of the spans (default kite).
	ServiceName string `yaml:"service_name,omitempty"`
}

// Check reports why the collector's address cannot be used.
func (t Telemetry) Check() error {
	u, err := url.Parse(t.TracesTo)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("telemetry.traces_to must be an http(s) address, such as https://collector.example:4318/v1/traces")
	}
	if u.Scheme == "http" {
		if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("telemetry.traces_to must be https (plain http is accepted only for this machine)")
		}
	}
	return nil
}

// Audit configures copies of the audit log kept somewhere else.
type Audit struct {
	// ExportTo is where `kite serve` sends the audit chain with a signed
	// head: a directory (a new file each time), an https address (one
	// POST) or a syslog collector (syslog+tls://host:6514, the entries it
	// does not have yet). Empty: no copies are made.
	ExportTo string `yaml:"export_to,omitempty"`
	// ExportEveryHours is how often (default 24).
	ExportEveryHours int `yaml:"export_every_hours,omitempty"`
	// ExportHeaders are sent to an https address; "secret:<name>" is read
	// from the vault.
	ExportHeaders map[string]string `yaml:"export_headers,omitempty"`
}

// ExportEvery is the interval between copies.
func (a Audit) ExportEvery() time.Duration {
	if a.ExportEveryHours <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(a.ExportEveryHours) * time.Hour
}

// Plugins configures MCP apps.
type Plugins struct {
	// StartTimeoutSec bounds how long one app may take to start (default 20).
	// Apps start in the background; this only decides when one is given up on.
	StartTimeoutSec int `yaml:"start_timeout_sec,omitempty"`
	// DeferAbove is how many app tools are sent to the model outright; with
	// more, the model looks them up with find_tools (default 25).
	DeferAbove int `yaml:"defer_above,omitempty"`
	// Isolation "none" starts apps outside the OS isolation, "container"
	// starts each app in a machine of its own (as sandbox.isolation:
	// container does for sessions). Empty: they run under sandbox.isolation,
	// like commands, and on the host when that is container.
	Isolation string `yaml:"isolation,omitempty"`
	// AllowUnisolated lets an app whose manifest says isolation: none run
	// outside the isolation. Off, such an app is not started. Only this
	// file can turn it on: a project's files cannot.
	AllowUnisolated bool `yaml:"allow_unisolated,omitempty"`
}

// PluginIsolation is the isolation mode apps run under.
func (c *Config) PluginIsolation() string {
	if c.Plugins.Isolation == "none" || c.Plugins.Isolation == "container" {
		return c.Plugins.Isolation
	}
	if c.Sandbox.Isolation == "container" {
		// an app serves every session; it is not put into the machine of one
		return "auto"
	}
	return c.Sandbox.Isolation
}

// Bots configures the chat bots. Each runs while `kite serve` runs and only
// when its section is present.
type Bots struct {
	Telegram *Bot `yaml:"telegram,omitempty"`
	Discord  *Bot `yaml:"discord,omitempty"`
	Slack    *Bot `yaml:"slack,omitempty"`
}

// Bot is one chat bot.
type Bot struct {
	// Connection names the connection (kite connect add telegram) whose token
	// the bot uses; default: the platform's name.
	Connection string `yaml:"connection,omitempty"`
	// AppConnection, for Slack only, names the connection that holds the
	// app-level token (xapp-...) Socket Mode connects with; default slack-app.
	AppConnection string `yaml:"app_connection,omitempty"`
	// Allowed are the user IDs the bot takes orders from. Nobody else can
	// use it; an empty list keeps the bot off.
	Allowed []string `yaml:"allowed"`
	// Workspaces maps short names to project directories: /run <name> <task>.
	// A chat can never name a path itself.
	Workspaces map[string]string `yaml:"workspaces"`
	// Permission of the runs it starts: read-only (default) or
	// workspace-write. full is refused.
	Permission string `yaml:"permission,omitempty"`
	// BudgetUSD per run; 0 means $1.
	BudgetUSD float64 `yaml:"budget_usd,omitempty"`
	// NotifyChat, when set, also receives the notifications of runs the bot
	// did not start (scheduled, webhook, dashboard): approvals, finished and
	// failed runs.
	NotifyChat string `yaml:"notify_chat,omitempty"`
	// Channels, when set, are the only channels or groups (by ID) the bot
	// listens and posts in; direct messages are not affected.
	Channels []string `yaml:"channels,omitempty"`
	// Guilds, for Discord, are the only servers (by ID) the bot listens in.
	Guilds []string `yaml:"guilds,omitempty"`
	// DMOnly keeps the bot to direct messages: it ignores every channel.
	DMOnly bool `yaml:"dm_only,omitempty"`
}

// Updates controls the check for a newer Kite release.
type Updates struct {
	// Check is on unless set to false. The check is one GET to the releases
	// API, at most once a day; nothing about you or your work is sent.
	Check *bool `yaml:"check,omitempty"`
}

// Enabled reports whether the release check may run.
func (u Updates) Enabled() bool { return u.Check == nil || *u.Check }

// Path returns the file the config was loaded from.
func (c *Config) Path() string { return c.path }

// Dir returns Kite's per-user directory, creating it if needed.
func Dir() (string, error) {
	if d := os.Getenv("KITE_HOME"); d != "" {
		return d, os.MkdirAll(d, 0o700)
	}
	base, err := os.UserConfigDir()
	if err != nil {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return "", fmt.Errorf("cannot locate config dir: %w", err)
		}
		base = filepath.Join(home, ".config")
	}
	d := filepath.Join(base, "kite")
	return d, os.MkdirAll(d, 0o700)
}

// Load reads config.yaml from the Kite directory, creating it with defaults on first run.
func Load() (*Config, error) {
	dir, err := Dir()
	if err != nil {
		return nil, err
	}
	return LoadFile(filepath.Join(dir, "config.yaml"))
}

// LoadFile reads a config file, writing defaults if it does not exist.
func LoadFile(path string) (*Config, error) {
	cfg := Default()
	cfg.path = path
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := cfg.Save(); err != nil {
			return nil, err
		}
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.path = path
	cfg.fill()
	return cfg, cfg.Validate()
}

// Save writes the config back to disk.
func (c *Config) Save() error {
	data, err := yaml.Marshal(c)
	if err != nil {
		return err
	}
	header := "# Kite configuration. Docs: https://github.com/devmoos/kite#configuration\n" +
		"# Model prices are USD per 1M tokens. Providers change prices often: verify them.\n"
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(c.path, append([]byte(header), data...), 0o600)
}

// fill sets zero values that must not stay zero.
func (c *Config) fill() {
	d := Default()
	if c.DefaultMode == "" {
		c.DefaultMode = d.DefaultMode
	}
	if c.Policy.Permission == "" {
		c.Policy.Permission = d.Policy.Permission
	}
	if c.Policy.CommandTimeoutSec <= 0 {
		c.Policy.CommandTimeoutSec = d.Policy.CommandTimeoutSec
	}
	if c.Policy.MaxOutputBytes <= 0 {
		c.Policy.MaxOutputBytes = d.Policy.MaxOutputBytes
	}
	if c.Agent.MaxSteps <= 0 {
		c.Agent.MaxSteps = d.Agent.MaxSteps
	}
	if c.Agent.CompactAtFrac <= 0 || c.Agent.CompactAtFrac >= 1 {
		c.Agent.CompactAtFrac = d.Agent.CompactAtFrac
	}
	if c.Agent.EscalateAfter <= 0 {
		c.Agent.EscalateAfter = d.Agent.EscalateAfter
	}
	if c.Budget.DowngradeAt <= 0 || c.Budget.DowngradeAt > 1 {
		c.Budget.DowngradeAt = d.Budget.DowngradeAt
	}
	if c.Server.Addr == "" {
		c.Server.Addr = d.Server.Addr
	}
	if c.Server.RatePerMinute <= 0 {
		c.Server.RatePerMinute = d.Server.RatePerMinute
	}
	if c.Server.MaxPermission == "" {
		c.Server.MaxPermission = d.Server.MaxPermission
	}
	if c.Sandbox.Isolation == "" {
		c.Sandbox.Isolation = "auto"
	}
	for k, v := range d.Providers {
		if _, ok := c.Providers[k]; !ok {
			if c.Providers == nil {
				c.Providers = map[string]Provider{}
			}
			c.Providers[k] = v
		}
	}
	if len(c.Models) == 0 {
		c.Models = d.Models
	}
	if len(c.Tiers) == 0 {
		c.Tiers = d.Tiers
	}
}

// Modes are the router modes.
var Modes = []string{"auto", "fast", "smart", "max", "cheap", "local"}

// Permissions are the policy permission modes, from least to most privileged.
var Permissions = []string{"read-only", "ask", "workspace-write", "full"}

// PermissionRank orders permission modes; higher is more privileged. -1 if unknown.
func PermissionRank(p string) int {
	for i, v := range Permissions {
		if v == p {
			return i
		}
	}
	return -1
}

// Validate checks internal consistency.
func (c *Config) Validate() error {
	var problems []string
	if c.Plugins.Isolation != "" && c.Plugins.Isolation != "none" && c.Plugins.Isolation != "container" {
		problems = append(problems, "plugins.isolation must be empty, none or container")
	}
	if _, err := c.Server.ProxyNets(); err != nil {
		problems = append(problems, err.Error())
	}
	for _, w := range c.Proof.Watch {
		if !proof.ValidWatch(w) {
			return fmt.Errorf("proof: watch names %q; it can name model, project, apps and kite", w)
		}
	}
	if err := c.Proof.Rule().Check(); err != nil {
		problems = append(problems, err.Error())
	}
	if c.Telemetry.TracesTo != "" {
		if err := c.Telemetry.Check(); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if (c.Server.TLSCert == "") != (c.Server.TLSKey == "") {
		problems = append(problems, "server.tls_cert and server.tls_key must be set together")
	}
	if !contains(Modes, c.DefaultMode) {
		problems = append(problems, fmt.Sprintf("default_mode %q is not one of %v", c.DefaultMode, Modes))
	}
	if PermissionRank(c.Policy.Permission) < 0 {
		problems = append(problems, fmt.Sprintf("policy.permission %q is not one of %v", c.Policy.Permission, Permissions))
	}
	if PermissionRank(c.Server.MaxPermission) < 0 {
		problems = append(problems, fmt.Sprintf("server.max_permission %q is not one of %v", c.Server.MaxPermission, Permissions))
	}
	for name, m := range c.Models {
		if _, ok := c.Providers[m.Provider]; !ok {
			problems = append(problems, fmt.Sprintf("model %q uses unknown provider %q", name, m.Provider))
		}
		if m.ID == "" {
			problems = append(problems, fmt.Sprintf("model %q has no id", name))
		}
		if p := m.Price.OffPeak; p != nil {
			if _, err := ParseClock(p.StartUTC); err != nil {
				problems = append(problems, fmt.Sprintf("model %q off_peak.start_utc: %v", name, err))
			}
			if _, err := ParseClock(p.EndUTC); err != nil {
				problems = append(problems, fmt.Sprintf("model %q off_peak.end_utc: %v", name, err))
			}
		}
	}
	for tier, names := range c.Tiers {
		for _, n := range names {
			if _, ok := c.Models[n]; !ok {
				problems = append(problems, fmt.Sprintf("tier %q references unknown model %q", tier, n))
			}
		}
	}
	if !validIsolation[c.Sandbox.Isolation] {
		problems = append(problems, fmt.Sprintf("sandbox.isolation %q must be auto, none, bwrap, landlock, seatbelt, job, strict or container", c.Sandbox.Isolation))
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("invalid config %s:\n  - %s", c.path, strings.Join(problems, "\n  - "))
	}
	return nil
}

// ParseClock parses "HH:MM" into a duration since midnight.
func ParseClock(s string) (time.Duration, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("want HH:MM, got %q", s)
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, nil
}

// ModelNames returns all model aliases sorted.
func (c *Config) ModelNames() []string {
	out := make([]string, 0, len(c.Models))
	for k := range c.Models {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

var validIsolation = map[string]bool{"auto": true, "none": true, "bwrap": true, "landlock": true, "seatbelt": true, "job": true, "strict": true, "container": true}

// RequestHeaders are the headers of a model request in the given session: the
// provider's own, with "{session}" filled in, over the ones its service is
// known to require. OpenCode's gateway refuses a chat request without a stable
// session ID, so a provider on that host gets one even when its entry in the
// config was written before Kite knew that.
func (p Provider) RequestHeaders(session string) map[string]string {
	out := make(map[string]string, len(p.Headers)+1)
	if u, err := url.Parse(p.BaseURL); err == nil {
		if h := strings.ToLower(u.Hostname()); h == "opencode.ai" || strings.HasSuffix(h, ".opencode.ai") {
			out["x-opencode-session"] = "{session}"
		}
	}
	for k, v := range p.Headers {
		for d := range out {
			if strings.EqualFold(d, k) {
				delete(out, d)
			}
		}
		out[k] = v
	}
	for k, v := range out {
		out[k] = strings.ReplaceAll(v, "{session}", session)
	}
	return out
}
