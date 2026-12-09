// Package connect lets the agent work with outside services (GitHub, Slack,
// Jira, ...) through their HTTP APIs.
//
// A provider is a YAML file that describes one API: where it lives, how a
// request is authenticated, how its lists are paged, and the operations worth
// offering. A connection is a provider plus the user's credentials, kept in an
// encrypted store. Every operation of a connected provider becomes one agent
// tool with its own schema; the model never sees a credential.
package connect

import (
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed providers/*.yaml
var builtin embed.FS

// Provider describes one API.
type Provider struct {
	Name    string `yaml:"name"`
	Title   string `yaml:"title"`
	Docs    string `yaml:"docs,omitempty"`
	BaseURL string `yaml:"base_url"`
	// Vars are the parts of the address or headers that differ per account,
	// such as a Jira site name. They are written {name} where they are used.
	Vars []Var `yaml:"vars,omitempty"`
	Auth Auth  `yaml:"auth"`
	// OAuth says how to obtain a token in the browser. Without it the user
	// supplies a token or key.
	OAuth   *OAuth            `yaml:"oauth,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty"`
	// Query parameters sent with every request, for values that are not
	// secret (Trello's application key). Vars are filled in.
	Query map[string]string `yaml:"query,omitempty"`
	// Encoding of request bodies: "json" (default) or "form".
	Encoding string `yaml:"encoding,omitempty"`
	// OKField names a boolean in the response that is false on failure, for
	// APIs that answer 200 to everything (Slack: "ok"). ErrorField is where the
	// reason then is.
	OKField    string `yaml:"ok_field,omitempty"`
	ErrorField string `yaml:"error_field,omitempty"`
	// Test is a harmless request that proves the credentials work.
	Test       string      `yaml:"test,omitempty"`
	Pagination *Pagination `yaml:"pagination,omitempty"`
	Operations []Operation `yaml:"operations"`

	// Source is "built-in" or the file the provider was read from.
	Source string `yaml:"-"`
}

// Var is one per-account value.
type Var struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
	Default     string `yaml:"default,omitempty"`
}

// Auth says how a credential is put on a request.
type Auth struct {
	// Type is "bearer" (Authorization: Bearer <token>), "header" (a named
	// header), "query" (a query parameter), "basic" (user and password),
	// "path" (the token is part of the address: base_url has {token}) or
	// "none".
	Type string `yaml:"type"`
	// Name is the header or query parameter for "header" and "query".
	Name string `yaml:"name,omitempty"`
	// Prefix goes before the token: "Bearer " by default for "bearer", nothing
	// for "header".
	Prefix string `yaml:"prefix,omitempty"`
	// Help tells the user where to get the credential.
	Help string `yaml:"help,omitempty"`
	// Also lists further secret values the service wants on every request
	// next to the main credential (Datadog's application key).
	Also []Extra `yaml:"also,omitempty"`
}

// Extra is a second secret value sent with every request.
type Extra struct {
	// Name is what the user calls it: --secret-env name=VAR.
	Name string `yaml:"name"`
	// Header or Query is where it goes; exactly one is set.
	Header string `yaml:"header,omitempty"`
	Query  string `yaml:"query,omitempty"`
	Prefix string `yaml:"prefix,omitempty"`
	Help   string `yaml:"help,omitempty"`
}

// OAuth describes an OAuth 2.0 authorization server.
type OAuth struct {
	// Grant is "authorization_code" (default) or "client_credentials".
	Grant        string   `yaml:"grant,omitempty"`
	AuthorizeURL string   `yaml:"authorize_url,omitempty"`
	TokenURL     string   `yaml:"token_url"`
	Scopes       []string `yaml:"scopes,omitempty"`
	// ScopeSeparator joins scopes; a space by default.
	ScopeSeparator string `yaml:"scope_separator,omitempty"`
	// PKCE adds a code challenge. On by default; some servers reject it.
	PKCE *bool `yaml:"pkce,omitempty"`
	// ClientAuth is how the client proves itself to the token endpoint:
	// "body" (default) or "basic".
	ClientAuth string `yaml:"client_auth,omitempty"`
	// Params are extra query parameters for the authorize address.
	Params map[string]string `yaml:"params,omitempty"`
	// TokenPath is where the access token is in the token response when it is
	// not at the top ("authed_user.access_token").
	TokenPath string `yaml:"token_path,omitempty"`
}

// Pagination says how a list continues.
type Pagination struct {
	// Type is "link" (Link header with rel="next"), "cursor" (the response
	// carries a value to send back), "offset" (skip N) or "page" (page number).
	Type string `yaml:"type"`
	// CursorPath is where the next cursor is in the response. A full address
	// there is followed as it is.
	CursorPath string `yaml:"cursor_path,omitempty"`
	// LastItem is used instead of CursorPath by APIs that continue after the
	// last item of the page (Stripe: "id"). It names that item's field.
	LastItem string `yaml:"last_item,omitempty"`
	// CursorParam is the request parameter that takes the cursor.
	CursorParam string `yaml:"cursor_param,omitempty"`
	// MorePath names a boolean that is true while there is more (optional).
	MorePath string `yaml:"more_path,omitempty"`
	// OffsetParam and LimitParam are for "offset"; PageParam for "page".
	OffsetParam string `yaml:"offset_param,omitempty"`
	LimitParam  string `yaml:"limit_param,omitempty"`
	PageParam   string `yaml:"page_param,omitempty"`
	// FirstPage is the number of the first page for "page": 1 unless the API
	// counts from 0.
	FirstPage *int `yaml:"first_page,omitempty"`
	// In is where the parameter goes: "query" (default) or "body".
	In string `yaml:"in,omitempty"`
}

// Operation is one thing the API can do; it becomes one tool.
type Operation struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Method      string `yaml:"method,omitempty"`
	Path        string `yaml:"path,omitempty"`
	// GraphQL is a GraphQL document. The operation is then a POST of the
	// document to Path, and the parameters are its variables.
	GraphQL string `yaml:"graphql,omitempty"`
	// ReadOnly: the operation changes nothing. Defaults to true for GET and
	// HEAD and for a GraphQL query.
	ReadOnly *bool `yaml:"read_only,omitempty"`
	// Destructive marks deletes and the like in the description for the user.
	Destructive bool    `yaml:"destructive,omitempty"`
	Params      []Param `yaml:"params,omitempty"`
	// Fixed values are sent with every call of the operation: in the body
	// where the method has one, otherwise in the query. A dotted name in a
	// JSON body makes nested objects. An argument of the same name wins.
	Fixed map[string]any `yaml:"fixed,omitempty"`
	// Paginate: the list continues the way the provider's pagination says.
	Paginate bool `yaml:"paginate,omitempty"`
	// Items is where the list is in the response ("" when the response is the
	// list itself).
	Items string `yaml:"items,omitempty"`
	// Pick keeps only these fields of the object, or of every item of the
	// list, unless the caller asks for everything. API answers are large.
	Pick []string `yaml:"pick,omitempty"`
	// Encoding and Headers override the provider's for this operation.
	Encoding string            `yaml:"encoding,omitempty"`
	Headers  map[string]string `yaml:"headers,omitempty"`
}

// Param is one argument of an operation.
type Param struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
	// In is "path", "query", "body" or "header". By default: path when the
	// path names it, otherwise query for GET, HEAD and DELETE and body for
	// the rest.
	In string `yaml:"in,omitempty"`
	// Type is a JSON schema type; "string" by default.
	Type     string   `yaml:"type,omitempty"`
	Required bool     `yaml:"required,omitempty"`
	Enum     []string `yaml:"enum,omitempty"`
	// Default is sent when the caller leaves the argument out.
	Default any `yaml:"default,omitempty"`
	// As is the name on the wire when it differs ("labels[]", "fields.summary").
	// A dotted name in a JSON body makes nested objects. A single dot means
	// the argument is the whole body.
	As string `yaml:"as,omitempty"`
	// Slashes keeps the / of a path value as they are (a file path inside a
	// repository). Otherwise a slash is escaped, as an ID with one needs.
	Slashes bool `yaml:"slashes,omitempty"`
}

var (
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	opRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,47}$`)
	paramRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,47}$`)
	holeRE  = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
	varRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// reserved are argument names every tool has for itself.
var reserved = map[string]bool{"pages": true, "all_fields": true}

// IsReadOnly reports whether the operation changes nothing.
func (o *Operation) IsReadOnly() bool {
	if o.ReadOnly != nil {
		return *o.ReadOnly
	}
	if o.GraphQL != "" {
		return !strings.HasPrefix(strings.TrimSpace(o.GraphQL), "mutation")
	}
	m := o.method()
	return m == "GET" || m == "HEAD"
}

func (o *Operation) method() string {
	if o.GraphQL != "" {
		return "POST"
	}
	if o.Method == "" {
		return "GET"
	}
	return strings.ToUpper(o.Method)
}

// where returns the place a parameter goes.
func (o *Operation) where(p Param) string {
	if p.In != "" {
		return p.In
	}
	if o.GraphQL != "" {
		return "body"
	}
	if strings.Contains(o.Path, "{"+p.Name+"}") {
		return "path"
	}
	switch o.method() {
	case "GET", "HEAD", "DELETE":
		return "query"
	}
	return "body"
}

func (p Param) wire() string {
	if p.As != "" {
		return p.As
	}
	return p.Name
}

// Op returns the operation called name.
func (p *Provider) Op(name string) (*Operation, bool) {
	for i := range p.Operations {
		if p.Operations[i].Name == name {
			return &p.Operations[i], true
		}
	}
	return nil, false
}

// Validate checks a provider thoroughly: a mistake in a definition should be
// found when it is loaded, not in the middle of a run.
func (p *Provider) Validate() error {
	if !nameRE.MatchString(p.Name) {
		return fmt.Errorf("name %q: use lower-case letters, digits, - and _ (at most 32)", p.Name)
	}
	if strings.Contains(p.Name, "__") {
		return fmt.Errorf("name %q: no double underscore", p.Name)
	}
	vars := map[string]bool{}
	for _, v := range p.Vars {
		if !paramRE.MatchString(v.Name) {
			return fmt.Errorf("var %q: bad name", v.Name)
		}
		if v.Default != "" && !varRE.MatchString(v.Default) {
			return fmt.Errorf("var %s: default %q is not a plain host or name", v.Name, v.Default)
		}
		vars[v.Name] = true
	}
	checkHoles := func(what, s string, extra map[string]bool) error {
		for _, m := range holeRE.FindAllStringSubmatch(s, -1) {
			if !vars[m[1]] && !extra[m[1]] {
				return fmt.Errorf("%s: {%s} is not a declared var", what, m[1])
			}
		}
		return nil
	}
	if err := checkURL("base_url", p.BaseURL, true); err != nil {
		return err
	}
	baseHoles := map[string]bool{}
	if p.Auth.Type == "path" {
		baseHoles["token"] = true
		if !strings.Contains(p.BaseURL, "{token}") {
			return errors.New("auth: type path needs {token} in base_url")
		}
		if u, err := url.Parse(strings.ReplaceAll(p.BaseURL, "{token}", "KITETOKEN")); err != nil || strings.Contains(u.Host, "KITETOKEN") {
			return errors.New("auth: {token} belongs in the path of base_url, not in the host")
		}
	}
	if err := checkHoles("base_url", p.BaseURL, baseHoles); err != nil {
		return err
	}
	also := map[string]bool{}
	for _, e := range p.Auth.Also {
		if !paramRE.MatchString(e.Name) || also[e.Name] || e.Name == "token" {
			return fmt.Errorf("auth.also: bad or repeated name %q", e.Name)
		}
		also[e.Name] = true
		if (e.Header == "") == (e.Query == "") {
			return fmt.Errorf("auth.also %s: give header or query, one of them", e.Name)
		}
	}
	for k, v := range p.Query {
		if err := checkHoles("query "+k, v, nil); err != nil {
			return err
		}
	}
	switch p.Auth.Type {
	case "bearer", "basic", "none", "path":
	case "header", "query":
		if p.Auth.Name == "" {
			return fmt.Errorf("auth: type %s needs a name", p.Auth.Type)
		}
	default:
		return fmt.Errorf("auth: unknown type %q (bearer, header, query, basic, path, none)", p.Auth.Type)
	}
	if o := p.OAuth; o != nil {
		switch o.Grant {
		case "", "authorization_code":
			if err := checkURL("oauth.authorize_url", o.AuthorizeURL, true); err != nil {
				return err
			}
			if err := checkHoles("oauth.authorize_url", o.AuthorizeURL, nil); err != nil {
				return err
			}
		case "client_credentials":
		default:
			return fmt.Errorf("oauth: unknown grant %q", o.Grant)
		}
		if err := checkURL("oauth.token_url", o.TokenURL, true); err != nil {
			return err
		}
		if err := checkHoles("oauth.token_url", o.TokenURL, nil); err != nil {
			return err
		}
		if o.ClientAuth != "" && o.ClientAuth != "body" && o.ClientAuth != "basic" {
			return fmt.Errorf("oauth: client_auth is body or basic, not %q", o.ClientAuth)
		}
		if p.Auth.Type == "basic" || p.Auth.Type == "none" || p.Auth.Type == "path" {
			return fmt.Errorf("oauth: a token cannot be sent with auth type %s", p.Auth.Type)
		}
	}
	for k, v := range p.Headers {
		if err := checkHoles("header "+k, v, nil); err != nil {
			return err
		}
	}
	if err := checkEncoding(p.Encoding); err != nil {
		return err
	}
	if pg := p.Pagination; pg != nil {
		switch pg.Type {
		case "link":
		case "cursor":
			if pg.CursorPath == "" && pg.LastItem == "" {
				return errors.New("pagination: cursor needs cursor_path or last_item")
			}
			if pg.LastItem != "" && pg.CursorParam == "" {
				return errors.New("pagination: last_item needs cursor_param")
			}
		case "offset":
			if pg.OffsetParam == "" {
				return errors.New("pagination: offset needs offset_param")
			}
		case "page":
			if pg.PageParam == "" {
				return errors.New("pagination: page needs page_param")
			}
		default:
			return fmt.Errorf("pagination: unknown type %q (link, cursor, offset, page)", pg.Type)
		}
		if pg.In != "" && pg.In != "query" && pg.In != "body" {
			return fmt.Errorf("pagination: in is query or body, not %q", pg.In)
		}
	}
	if strings.Contains(p.Test, "#") {
		return fmt.Errorf("test %q: no fragment", p.Test)
	}
	if p.Test != "" && !strings.HasPrefix(p.Test, "/") {
		return fmt.Errorf("test %q: a path starting with /", p.Test)
	}
	if len(p.Operations) == 0 {
		return errors.New("no operations")
	}
	seen := map[string]bool{}
	for i := range p.Operations {
		o := &p.Operations[i]
		if !opRE.MatchString(o.Name) || strings.Contains(o.Name, "__") {
			return fmt.Errorf("operation %q: use lower-case letters, digits and single _", o.Name)
		}
		if o.Name == rawOp {
			return fmt.Errorf("operation %q: the name is taken by the general request tool", o.Name)
		}
		if seen[o.Name] {
			return fmt.Errorf("operation %s: defined twice", o.Name)
		}
		seen[o.Name] = true
		fail := func(format string, a ...any) error {
			return fmt.Errorf("operation %s: %s", o.Name, fmt.Sprintf(format, a...))
		}
		if strings.TrimSpace(o.Description) == "" {
			return fail("no description")
		}
		switch o.method() {
		case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
		default:
			return fail("method %q", o.Method)
		}
		if o.GraphQL != "" && o.Method != "" && strings.ToUpper(o.Method) != "POST" {
			return fail("a graphql operation is always a POST")
		}
		if !strings.HasPrefix(o.Path, "/") && !(o.GraphQL != "" && o.Path == "") {
			return fail("path %q must start with /", o.Path)
		}
		if strings.ContainsAny(o.Path, "?#") {
			return fail("path %q: put query parameters in params", o.Path)
		}
		if err := checkEncoding(o.Encoding); err != nil {
			return fail("%v", err)
		}
		if o.Paginate && p.Pagination == nil {
			return fail("paginate without a pagination block on the provider")
		}
		names := map[string]bool{}
		inPath := map[string]bool{}
		for _, prm := range o.Params {
			if !paramRE.MatchString(prm.Name) {
				return fail("param %q: bad name", prm.Name)
			}
			if reserved[prm.Name] {
				return fail("param %s: the name is reserved", prm.Name)
			}
			if names[prm.Name] {
				return fail("param %s: defined twice", prm.Name)
			}
			names[prm.Name] = true
			switch prm.Type {
			case "", "string", "integer", "number", "boolean", "array", "object":
			default:
				return fail("param %s: type %q", prm.Name, prm.Type)
			}
			if len(prm.Enum) > 0 && prm.Type != "" && prm.Type != "string" {
				return fail("param %s: enum is for strings", prm.Name)
			}
			switch o.where(prm) {
			case "path":
				if !strings.Contains(o.Path, "{"+prm.Name+"}") {
					return fail("param %s is in: path but the path has no {%s}", prm.Name, prm.Name)
				}
				if prm.Type == "array" || prm.Type == "object" {
					return fail("param %s: a path value cannot be %s", prm.Name, prm.Type)
				}
				inPath[prm.Name] = true
			case "query", "header":
				if prm.Type == "object" {
					return fail("param %s: an object cannot go in the %s", prm.Name, o.where(prm))
				}
			case "body":
				if m := o.method(); m == "GET" || m == "HEAD" {
					return fail("param %s: %s has no body", prm.Name, m)
				}
				if prm.As == "." {
					if prm.Type != "object" && prm.Type != "array" {
						return fail("param %s: the whole body must be an object or an array", prm.Name)
					}
					for _, other := range o.Params {
						if other.Name != prm.Name && o.where(other) == "body" {
							return fail("param %s is the whole body, so %s cannot be in it too", prm.Name, other.Name)
						}
					}
					if len(o.Fixed) > 0 || o.GraphQL != "" {
						return fail("param %s is the whole body: no fixed values or graphql next to it", prm.Name)
					}
				}
			default:
				return fail("param %s: in %q (path, query, body, header)", prm.Name, prm.In)
			}
		}
		for _, m := range holeRE.FindAllStringSubmatch(o.Path, -1) {
			if !inPath[m[1]] && !vars[m[1]] {
				return fail("path names {%s} but there is no such param or var", m[1])
			}
		}
		for _, prm := range o.Params {
			if o.where(prm) == "path" && !prm.Required && prm.Default == nil {
				return fail("param %s: a path value must be required or have a default", prm.Name)
			}
		}
	}
	return nil
}

func checkEncoding(e string) error {
	switch e {
	case "", "json", "form":
		return nil
	}
	return fmt.Errorf("encoding is json or form, not %q", e)
}

// checkURL accepts https addresses, and http only for this machine (tests and
// self-hosted services on localhost).
func checkURL(what, raw string, holes bool) error {
	if raw == "" {
		return fmt.Errorf("%s is missing", what)
	}
	probe := raw
	if holes {
		probe = holeRE.ReplaceAllString(raw, "x")
	}
	u, err := url.Parse(probe)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%s %q is not an address", what, raw)
	}
	if u.User != nil {
		return fmt.Errorf("%s: no user or password in the address", what)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && isLoopback(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("%s %q: only https (http is accepted for localhost)", what, raw)
}

func isLoopback(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// Parse reads one provider definition.
func Parse(data []byte) (*Provider, error) {
	var p Provider
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Dir is where the user's own provider definitions live.
func Dir(kiteDir string) string { return filepath.Join(kiteDir, "providers") }

// Catalog is the set of known providers.
type Catalog struct {
	byName map[string]*Provider
	// Problems lists user files that could not be used.
	Problems []string
}

// LoadCatalog reads the built-in providers and then the user's. A user file
// with the name of a built-in provider replaces it.
func LoadCatalog(kiteDir string) *Catalog {
	c := &Catalog{byName: map[string]*Provider{}}
	entries, _ := builtin.ReadDir("providers")
	for _, e := range entries {
		data, err := builtin.ReadFile("providers/" + e.Name())
		if err != nil {
			continue
		}
		p, err := Parse(data)
		if err != nil {
			c.Problems = append(c.Problems, "built-in "+e.Name()+": "+err.Error())
			continue
		}
		p.Source = "built-in"
		c.byName[p.Name] = p
	}
	if kiteDir == "" {
		return c
	}
	files, _ := filepath.Glob(filepath.Join(Dir(kiteDir), "*.yaml"))
	sort.Strings(files)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			c.Problems = append(c.Problems, f+": "+err.Error())
			continue
		}
		p, err := Parse(data)
		if err != nil {
			c.Problems = append(c.Problems, f+": "+err.Error())
			continue
		}
		p.Source = f
		c.byName[p.Name] = p
	}
	return c
}

// Get returns the provider called name.
func (c *Catalog) Get(name string) (*Provider, bool) {
	p, ok := c.byName[name]
	return p, ok
}

// Names lists the providers in order.
func (c *Catalog) Names() []string {
	out := make([]string, 0, len(c.byName))
	for n := range c.byName {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
