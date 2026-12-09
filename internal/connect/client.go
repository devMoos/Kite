package connect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxBody    = 8 << 20
	maxPages   = 20
	maxRetries = 3
	// maxWait caps how long one Retry-After is honoured.
	maxWait = 30 * time.Second
)

// Client talks to one provider as one connection.
type Client struct {
	P    *Provider
	Conn *Connection
	// Store, when set, keeps renewed tokens.
	Store *Store
	// OnSecret is told every new token, so it can be hidden from output.
	OnSecret func(string)
	HTTP     *http.Client

	mu   sync.Mutex // guards Conn's tokens
	wait func(context.Context, time.Duration) error
}

// NewClient returns a client for a connection.
func NewClient(p *Provider, conn *Connection, store *Store) *Client {
	c := &Client{P: p, Conn: conn, Store: store}
	c.HTTP = &http.Client{
		Timeout: 60 * time.Second,
		// A credential is for one host. Following a redirect elsewhere would
		// hand custom auth headers to whoever the redirect names.
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if req.URL.Host != via[0].URL.Host || req.URL.Scheme != via[0].URL.Scheme {
				return fmt.Errorf("refusing a redirect to another host (%s)", req.URL.Host)
			}
			return nil
		},
	}
	return c
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// request is one HTTP request before authentication.
type request struct {
	method  string
	url     *url.URL
	headers map[string]string
	body    map[string]any // nil: no body
	whole   any            // the body as given, when an argument is all of it
	form    bool
}

// Result is the answer to a call.
type Result struct {
	Status int
	Body   []byte
	Header http.Header
}

func (c *Client) base() (*url.URL, error) {
	raw, err := expandVars(c.P, c.Conn, c.P.BaseURL)
	if err != nil {
		return nil, err
	}
	if c.P.Auth.Type == "path" {
		c.mu.Lock()
		token := c.Conn.Token
		c.mu.Unlock()
		if token == "" {
			return nil, errors.New("the connection has no token")
		}
		raw = strings.ReplaceAll(raw, "{token}", url.PathEscape(token))
	}
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("base address %q is not usable", raw)
	}
	return u, nil
}

// sameHost reports whether u points at the provider's own host. Credentials
// are never sent anywhere else, whatever a response or an argument says.
func sameHost(base, u *url.URL) bool {
	return u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host)
}

// resolve joins an already escaped path to the base address.
func (c *Client) resolve(escapedPath string) (*url.URL, *url.URL, error) {
	base, err := c.base()
	if err != nil {
		return nil, nil, err
	}
	u, err := url.Parse(base.String() + escapedPath)
	if err != nil {
		return nil, nil, fmt.Errorf("path %q: %w", escapedPath, err)
	}
	if !sameHost(base, u) {
		return nil, nil, errors.New("the path leads to another host")
	}
	return base, u, nil
}

func scalar(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case bool:
		return strconv.FormatBool(x), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case json.Number:
		return x.String(), true
	case int:
		return strconv.Itoa(x), true
	case nil:
		return "", false
	}
	return "", false
}

// pathValue escapes one value for use inside a path.
func pathValue(name, v string, slashes bool) (string, error) {
	if v == "" {
		return "", fmt.Errorf("%s is empty", name)
	}
	// refused even when the slash would be escaped: some servers decode it
	// and then walk up
	for _, part := range strings.FieldsFunc(v, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == "." || part == ".." {
			return "", fmt.Errorf("%s: %q is not allowed in a path", name, part)
		}
	}
	if !slashes {
		return url.PathEscape(v), nil
	}
	parts := strings.Split(v, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/"), nil
}

// setNested stores v under a dotted key, making objects on the way.
func setNested(m map[string]any, key string, v any) {
	parts := strings.Split(key, ".")
	for _, p := range parts[:len(parts)-1] {
		next, ok := m[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[p] = next
		}
		m = next
	}
	m[parts[len(parts)-1]] = v
}

func checkType(p Param, v any) error {
	ok := true
	switch p.Type {
	case "", "string":
		_, ok = v.(string)
		if !ok {
			// models often send a number where an ID is a string
			if _, isNum := v.(float64); isNum {
				ok = true
			}
		}
	case "integer":
		f, isNum := v.(float64)
		ok = isNum && f == float64(int64(f))
	case "number":
		_, ok = v.(float64)
	case "boolean":
		_, ok = v.(bool)
	case "array":
		_, ok = v.([]any)
	case "object":
		_, ok = v.(map[string]any)
	}
	if !ok {
		t := p.Type
		if t == "" {
			t = "string"
		}
		return fmt.Errorf("%s must be %s", p.Name, article(t))
	}
	if len(p.Enum) > 0 {
		s, _ := v.(string)
		for _, e := range p.Enum {
			if e == s {
				return nil
			}
		}
		return fmt.Errorf("%s must be one of: %s", p.Name, strings.Join(p.Enum, ", "))
	}
	return nil
}

func article(t string) string {
	if t == "integer" || t == "array" || t == "object" {
		return "an " + t
	}
	return "a " + t
}

// build turns an operation and its arguments into a request.
func (c *Client) build(op *Operation, args map[string]any) (*request, error) {
	known := map[string]bool{}
	for _, p := range op.Params {
		known[p.Name] = true
	}
	for _, extra := range c.pagingParams(op) {
		known[extra.Name] = true
	}
	var unknown []string
	for k := range args {
		if !known[k] && !reserved[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		names := make([]string, 0, len(known))
		for k := range known {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("unknown argument %s. This tool takes: %s", strings.Join(unknown, ", "), strings.Join(names, ", "))
	}

	r := &request{method: op.method(), headers: map[string]string{}}
	enc := op.Encoding
	if enc == "" {
		enc = c.P.Encoding
	}
	r.form = enc == "form"
	query := url.Values{}
	body := map[string]any{}
	hasBody := false
	path := op.Path
	bodied := r.method != "GET" && r.method != "HEAD" && r.method != "DELETE"
	for k, v := range op.Fixed {
		v = normalise(v)
		switch {
		case !bodied:
			if s, ok := scalar(v); ok {
				query.Set(k, s)
			}
		case op.GraphQL != "" || r.form:
			body[k], hasBody = v, true
		default:
			setNested(body, k, v)
			hasBody = true
		}
	}
	params := append(append([]Param{}, op.Params...), c.pagingParams(op)...)
	for _, p := range params {
		v, given := args[p.Name]
		if !given || v == nil {
			if p.Default == nil {
				if p.Required {
					return nil, fmt.Errorf("%s is required", p.Name)
				}
				continue
			}
			v = normalise(p.Default)
		}
		if err := checkType(p, v); err != nil {
			return nil, err
		}
		switch op.where(p) {
		case "path":
			s, _ := scalar(v)
			esc, err := pathValue(p.Name, s, p.Slashes)
			if err != nil {
				return nil, err
			}
			path = strings.ReplaceAll(path, "{"+p.Name+"}", esc)
		case "query":
			if list, ok := v.([]any); ok {
				for _, item := range list {
					if s, ok := scalar(item); ok {
						query.Add(p.wire(), s)
					}
				}
			} else if s, ok := scalar(v); ok {
				query.Set(p.wire(), s)
			}
		case "header":
			if s, ok := scalar(v); ok {
				if strings.ContainsAny(s, "\r\n") {
					return nil, fmt.Errorf("%s: no line breaks in a header", p.Name)
				}
				r.headers[p.wire()] = s
			}
		case "body":
			if p.As == "." {
				r.whole = v
				continue
			}
			hasBody = true
			if op.GraphQL != "" || r.form {
				body[p.wire()] = v
			} else {
				setNested(body, p.wire(), v)
			}
		}
	}
	// account-wide holes left in the path ({site} and the like)
	path, err := expandVars(c.P, c.Conn, path)
	if err != nil {
		return nil, err
	}
	_, u, err := c.resolve(path)
	if err != nil {
		return nil, err
	}
	u.RawQuery = query.Encode()
	r.url = u
	if op.GraphQL != "" {
		r.body = map[string]any{"query": op.GraphQL, "variables": body}
		r.form = false
	} else if hasBody {
		// no arguments for the body, no body: some APIs refuse an empty object
		r.body = body
	}
	for k, v := range op.Headers {
		r.headers[k] = v
	}
	return r, nil
}

// normalise turns a YAML default into the shape JSON arguments have.
func normalise(v any) any {
	switch x := v.(type) {
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case []any:
		for i := range x {
			x[i] = normalise(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = normalise(x[k])
		}
	}
	return v
}

// pagingParams are the arguments the provider's paging adds to a list
// operation that does not declare them itself.
func (c *Client) pagingParams(op *Operation) []Param { return pagingParams(c.P, op) }

func pagingParams(p *Provider, op *Operation) []Param {
	pg := p.Pagination
	if !op.Paginate || pg == nil || op.GraphQL != "" {
		return nil
	}
	has := func(wire string) bool {
		for _, prm := range op.Params {
			if prm.wire() == wire || prm.Name == wire {
				return true
			}
		}
		return false
	}
	in := pg.In
	var out []Param
	add := func(wire, typ, desc string) {
		if wire == "" || has(wire) || !paramRE.MatchString(wire) {
			return
		}
		out = append(out, Param{Name: wire, In: in, Type: typ, Description: desc})
	}
	switch pg.Type {
	case "cursor":
		add(pg.CursorParam, "string", "Where to continue: the value a previous call reported under next.")
	case "offset":
		add(pg.OffsetParam, "integer", "How many results to skip.")
	case "page":
		add(pg.PageParam, "integer", "Page number.")
	}
	return out
}

// send performs a request with authentication, renewal and retries.
func (c *Client) send(ctx context.Context, r *request) (*Result, error) {
	wait := c.wait
	if wait == nil {
		wait = sleepCtx
	}
	renewed := false
	for attempt := 0; ; attempt++ {
		if err := c.fresh(ctx, false); err != nil {
			return nil, err
		}
		res, err := c.once(ctx, r)
		if err != nil {
			// a transport error on a request that changes nothing can be repeated
			if attempt < maxRetries && ctx.Err() == nil && (r.method == "GET" || r.method == "HEAD") {
				if werr := wait(ctx, backoff(attempt)); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, c.clean(err)
		}
		switch {
		case res.Status == http.StatusUnauthorized && !renewed:
			renewed = true
			if err := c.fresh(ctx, true); err != nil {
				return res, fmt.Errorf("HTTP 401 and the token could not be renewed: %w", err)
			}
			if c.canRenew() {
				continue
			}
		case res.Status == http.StatusTooManyRequests,
			(res.Status == 502 || res.Status == 503 || res.Status == 504) && (r.method == "GET" || r.method == "HEAD"):
			if attempt < maxRetries {
				d := retryAfter(res.Header, attempt)
				if d > maxWait {
					return res, fmt.Errorf("HTTP %d: the service asks to wait %s; try later", res.Status, d.Round(time.Second))
				}
				if werr := wait(ctx, d); werr != nil {
					return nil, werr
				}
				continue
			}
		}
		return res, nil
	}
}

func backoff(attempt int) time.Duration { return time.Duration(1<<attempt) * 500 * time.Millisecond }

// retryAfter reads how long the service wants us to wait.
func retryAfter(h http.Header, attempt int) time.Duration {
	if v := h.Get("Retry-After"); v != "" {
		if n, err := strconv.ParseFloat(v, 64); err == nil && n >= 0 {
			return time.Duration(n * float64(time.Second))
		}
		if t, err := http.ParseTime(v); err == nil {
			if d := time.Until(t); d > 0 {
				return d
			}
			return 0
		}
	}
	// GitHub and others say when the window resets instead
	if h.Get("X-RateLimit-Remaining") == "0" {
		if n, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if d := time.Until(time.Unix(n, 0)); d > 0 {
				return d
			}
		}
	}
	return backoff(attempt)
}

func (c *Client) canRenew() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.P.OAuth != nil && c.Conn.ClientID != "" && (c.Conn.Refresh != "" || c.P.OAuth.Grant == "client_credentials")
}

// fresh renews the token when it is about to expire, or right away with force.
func (c *Client) fresh(ctx context.Context, force bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && (c.Conn.Expiry.IsZero() || time.Until(c.Conn.Expiry) > time.Minute) {
		return nil
	}
	// another Kite may have renewed it meanwhile: a refresh token is often
	// good for one use only
	if c.Store != nil {
		defer c.Store.lock(ctx)()
		if stored, err := c.Store.Get(c.Conn.Name); err == nil && stored.Token != "" && stored.Token != c.Conn.Token {
			c.Conn.Token, c.Conn.Refresh, c.Conn.Expiry = stored.Token, stored.Refresh, stored.Expiry
			if c.OnSecret != nil {
				c.OnSecret(stored.Token)
			}
			if c.Conn.Expiry.IsZero() || time.Until(c.Conn.Expiry) > time.Minute {
				return nil
			}
		}
	}
	did, err := refreshToken(ctx, c.HTTP, c.P, c.Conn)
	if err != nil {
		return c.clean(err)
	}
	if !did {
		// no way to renew: the request goes out and its 401 is reported
		return nil
	}
	if c.OnSecret != nil {
		c.OnSecret(c.Conn.Token)
		if c.Conn.Refresh != "" {
			c.OnSecret(c.Conn.Refresh)
		}
	}
	if c.Store != nil {
		if err := c.Store.Put(c.Conn); err != nil {
			return fmt.Errorf("save the renewed token: %w", err)
		}
	}
	return nil
}

// clean removes the credential from an error text. Go's HTTP errors quote the
// address, and a key sent as a query parameter is part of it.
func (c *Client) clean(err error) error {
	if err == nil {
		return nil
	}
	msg := c.scrubMin(err.Error(), 1)
	if msg == err.Error() {
		return err
	}
	return errors.New(msg)
}

// scrub removes the connection's credentials from a text, also in the forms
// they take inside an address. A service that echoes a key back, in an error
// or in an answer, would otherwise hand it to the model. In an answer, values
// under eight characters are left alone: replacing them would damage
// ordinary data. An error is always cleaned in full.
func (c *Client) scrub(text string) string { return c.scrubMin(text, 8) }

func (c *Client) scrubMin(text string, min int) string {
	for _, s := range c.Conn.Secrets() {
		if len(s) < min {
			continue
		}
		text = strings.ReplaceAll(text, s, "[REDACTED]")
		text = strings.ReplaceAll(text, url.QueryEscape(s), "[REDACTED]")
		text = strings.ReplaceAll(text, url.PathEscape(s), "[REDACTED]")
	}
	return text
}

func (c *Client) once(ctx context.Context, r *request) (*Result, error) {
	var body io.Reader
	ctype := ""
	if r.whole != nil {
		data, err := json.Marshal(r.whole)
		if err != nil {
			return nil, err
		}
		body, ctype = bytes.NewReader(data), "application/json"
	} else if r.body != nil {
		if r.form {
			vals := url.Values{}
			for k, v := range r.body {
				if list, ok := v.([]any); ok {
					for _, item := range list {
						if s, ok := scalar(item); ok {
							vals.Add(k, s)
						}
					}
				} else if s, ok := scalar(v); ok {
					vals.Set(k, s)
				} else if v != nil {
					data, _ := json.Marshal(v)
					vals.Set(k, string(data))
				}
			}
			body, ctype = strings.NewReader(vals.Encode()), "application/x-www-form-urlencoded"
		} else {
			data, err := json.Marshal(r.body)
			if err != nil {
				return nil, err
			}
			body, ctype = bytes.NewReader(data), "application/json"
		}
	}
	u := *r.url
	c.mu.Lock()
	token, user := c.Conn.Token, c.Conn.User
	extra := make(map[string]string, len(c.Conn.Extra))
	for k, v := range c.Conn.Extra {
		extra[k] = v
	}
	c.mu.Unlock()
	if len(c.P.Query) > 0 || c.P.Auth.Type == "query" || len(c.P.Auth.Also) > 0 {
		q := u.Query()
		for k, v := range c.P.Query {
			ev, err := expandVars(c.P, c.Conn, v)
			if err != nil {
				return nil, err
			}
			q.Set(k, ev)
		}
		if c.P.Auth.Type == "query" && token != "" {
			q.Set(c.P.Auth.Name, token)
		}
		for _, e := range c.P.Auth.Also {
			if e.Query != "" && extra[e.Name] != "" {
				q.Set(e.Query, e.Prefix+extra[e.Name])
			}
		}
		u.RawQuery = q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kite")
	for k, v := range c.P.Headers {
		ev, err := expandVars(c.P, c.Conn, v)
		if err != nil {
			return nil, err
		}
		req.Header.Set(k, ev)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	// a definition may name its own JSON media type (application/vnd.api+json)
	if ctype != "" && (req.Header.Get("Content-Type") == "" || r.form) {
		req.Header.Set("Content-Type", ctype)
	}
	// authentication goes on last: no definition and no argument can replace it
	switch c.P.Auth.Type {
	case "bearer":
		if token != "" {
			prefix := c.P.Auth.Prefix
			if prefix == "" {
				prefix = "Bearer "
			}
			req.Header.Set("Authorization", prefix+token)
		}
	case "header":
		if token != "" {
			req.Header.Set(c.P.Auth.Name, c.P.Auth.Prefix+token)
		}
	case "basic":
		req.SetBasicAuth(user, token)
	}
	for _, e := range c.P.Auth.Also {
		if e.Header != "" && extra[e.Name] != "" {
			req.Header.Set(e.Header, e.Prefix+extra[e.Name])
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("the answer is larger than %d MB", maxBody>>20)
	}
	return &Result{Status: resp.StatusCode, Body: data, Header: resp.Header}, nil
}

// failure turns an unsuccessful answer into an error the model can act on.
func (c *Client) failure(res *Result, data any) error {
	if res.Status < 200 || res.Status > 299 {
		return fmt.Errorf("HTTP %d: %s", res.Status, snippet(res.Body))
	}
	m, _ := data.(map[string]any)
	if m == nil {
		return nil
	}
	if f := c.P.OKField; f != "" {
		if ok, isBool := lookup(m, f).(bool); isBool && !ok {
			reason := ""
			if c.P.ErrorField != "" {
				reason, _ = scalar(lookup(m, c.P.ErrorField))
			}
			if reason == "" {
				reason = snippet(res.Body)
			}
			return fmt.Errorf("the service refused: %s", reason)
		}
	}
	return nil
}

func snippet(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	if len(s) > 1500 {
		s = s[:1500] + "…"
	}
	if s == "" {
		return "(empty answer)"
	}
	return s
}

func decode(body []byte) any {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil
	}
	return v
}

// Call runs an operation. It returns text for the model: JSON, cut down to
// the fields the operation picks unless all_fields is set.
func (c *Client) Call(ctx context.Context, op *Operation, args map[string]any) (string, error) {
	out, err := c.call(ctx, op, args)
	return c.scrub(out), c.clean(err)
}

func (c *Client) call(ctx context.Context, op *Operation, args map[string]any) (string, error) {
	pages := 1
	if v, ok := args["pages"].(float64); ok && v >= 1 {
		pages = int(v)
		if pages > maxPages {
			pages = maxPages
		}
	}
	all, _ := args["all_fields"].(bool)
	r, err := c.build(op, args)
	if err != nil {
		return "", err
	}
	res, err := c.send(ctx, r)
	if err != nil {
		return "", err
	}
	data := decode(res.Body)
	if err := c.failure(res, data); err != nil {
		return "", err
	}
	if op.GraphQL != "" {
		m, _ := data.(map[string]any)
		if errs, ok := m["errors"].([]any); ok && len(errs) > 0 {
			return "", fmt.Errorf("GraphQL: %s", snippet(mustJSON(errs)))
		}
		if d, ok := m["data"]; ok {
			data = d
		}
	}
	if data == nil {
		if len(bytes.TrimSpace(res.Body)) == 0 {
			return fmt.Sprintf("done (HTTP %d, no content)", res.Status), nil
		}
		return string(res.Body), nil // not JSON: as it is
	}
	pick := op.Pick
	if all {
		pick = nil
	}
	if !op.Paginate || c.P.Pagination == nil {
		if op.Items != "" {
			if list, ok := lookup(data, op.Items).([]any); ok {
				out := map[string]any{"items": project(list, pick), "count": len(list)}
				if rest := envelope(data, op.Items); len(rest) > 0 {
					out["rest"] = rest
				}
				return string(mustJSON(out)), nil
			}
		}
		return string(mustJSON(project(data, pick))), nil
	}

	items, isList := lookup(data, op.Items).([]any)
	if !isList {
		return string(mustJSON(project(data, pick))), nil
	}
	fetched := 1
	next := c.next(r, res, data, items)
	for next != nil && next.req != nil && fetched < pages {
		res, err = c.send(ctx, next.req)
		if err != nil {
			return "", fmt.Errorf("page %d: %w", fetched+1, err)
		}
		data = decode(res.Body)
		if err := c.failure(res, data); err != nil {
			return "", fmt.Errorf("page %d: %w", fetched+1, err)
		}
		more, ok := lookup(data, op.Items).([]any)
		if !ok {
			next = nil
			break
		}
		fetched++
		items = append(items, more...)
		next = c.next(next.req, res, data, more)
	}
	out := map[string]any{"items": project(items, pick), "count": len(items)}
	if next != nil {
		out["more"] = true
		if len(next.hint) > 0 {
			out["next"] = c.argNames(op, next.hint)
		}
	}
	if rest := envelope(data, op.Items); len(rest) > 0 {
		out["rest"] = rest
	}
	return string(mustJSON(out)), nil
}

// envelope returns what a list answer carries next to the list itself when
// it is small: cursors, totals, "has more" flags. Without it a caller could
// not continue a list the paging rules do not cover.
func envelope(data any, items string) map[string]any {
	m, ok := data.(map[string]any)
	if !ok || items == "" {
		return nil
	}
	head, _, _ := strings.Cut(items, ".")
	out := map[string]any{}
	for k, v := range m {
		if k == head || v == nil {
			continue
		}
		if _, isList := v.([]any); isList {
			continue
		}
		if len(mustJSON(v)) <= 400 {
			out[k] = v
		}
	}
	return out
}

// argNames renames a continuation hint from wire names to the names the
// tool's arguments have, so the model can pass it back as it is.
func (c *Client) argNames(op *Operation, hint map[string]any) map[string]any {
	out := make(map[string]any, len(hint))
	for k, v := range hint {
		name := k
		for _, p := range append(append([]Param{}, op.Params...), c.pagingParams(op)...) {
			if p.wire() == k {
				name = p.Name
				break
			}
		}
		out[name] = v
	}
	return out
}

func mustJSON(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

// following is how a list continues: the request for the next page, and what
// the caller can pass to ask for it itself.
type following struct {
	req  *request
	hint map[string]any
}

var linkNext = regexp.MustCompile(`<([^>]+)>\s*;[^,]*\brel="?next"?[^,]*`)

// next works out the request for the page after the one just read; nil when
// the list is finished.
func (c *Client) next(r *request, res *Result, data any, page []any) *following {
	pg := c.P.Pagination
	got := len(page)
	clone := func() *request {
		n := *r
		u := *r.url
		n.url = &u
		if r.body != nil {
			n.body = make(map[string]any, len(r.body))
			for k, v := range r.body {
				n.body[k] = v
			}
		}
		return &n
	}
	set := func(n *request, key string, val any) {
		if pg.In == "body" {
			if n.body == nil {
				n.body = map[string]any{}
			}
			n.body[key] = val
			return
		}
		s, _ := scalar(val)
		q := n.url.Query()
		q.Set(key, s)
		n.url.RawQuery = q.Encode()
	}
	follow := func(raw string) *following {
		u, err := r.url.Parse(raw)
		if err != nil {
			return nil
		}
		base, err := c.base()
		if err != nil || !sameHost(base, u) {
			// never carry the credential to an address a response names
			return nil
		}
		n := clone()
		n.url = u
		hint := map[string]any{}
		old := r.url.Query()
		for k, v := range u.Query() {
			if len(v) > 0 && old.Get(k) != v[0] {
				hint[k] = v[0]
			}
		}
		return &following{req: n, hint: hint}
	}
	switch pg.Type {
	case "link":
		for _, h := range res.Header.Values("Link") {
			if m := linkNext.FindStringSubmatch(h); m != nil {
				// Sentry names a next page that it says is empty
				if strings.Contains(m[0], `results="false"`) {
					return nil
				}
				return follow(m[1])
			}
		}
		return nil
	case "cursor":
		if pg.MorePath != "" {
			if more, ok := lookup(data, pg.MorePath).(bool); ok && !more {
				return nil
			}
		}
		var cur string
		var ok bool
		if pg.LastItem != "" {
			if got == 0 {
				return nil
			}
			cur, ok = scalar(lookup(page[got-1], pg.LastItem))
		} else {
			cur, ok = scalar(lookup(data, pg.CursorPath))
		}
		if !ok || cur == "" {
			return nil
		}
		if strings.HasPrefix(cur, "http://") || strings.HasPrefix(cur, "https://") || (strings.HasPrefix(cur, "/") && !strings.HasPrefix(cur, "//")) {
			return follow(cur)
		}
		if pg.CursorParam == "" {
			return nil
		}
		n := clone()
		set(n, pg.CursorParam, cur)
		return &following{req: n, hint: map[string]any{pg.CursorParam: cur}}
	case "offset":
		if got == 0 {
			return nil
		}
		if pg.LimitParam != "" {
			if lim := intOf(r, pg, pg.LimitParam); lim > 0 && got < lim {
				return nil
			}
		}
		off := intOf(r, pg, pg.OffsetParam) + got
		n := clone()
		set(n, pg.OffsetParam, float64(off))
		return &following{req: n, hint: map[string]any{pg.OffsetParam: off}}
	case "page":
		if got == 0 {
			return nil
		}
		if pg.LimitParam != "" {
			if lim := intOf(r, pg, pg.LimitParam); lim > 0 && got < lim {
				return nil
			}
		}
		first := 1
		if pg.FirstPage != nil {
			first = *pg.FirstPage
		}
		page := first
		if has(r, pg, pg.PageParam) {
			page = intOf(r, pg, pg.PageParam)
		}
		if page < first {
			page = first
		}
		n := clone()
		set(n, pg.PageParam, float64(page+1))
		return &following{req: n, hint: map[string]any{pg.PageParam: page + 1}}
	}
	return nil
}

func has(r *request, pg *Pagination, key string) bool {
	if pg.In == "body" {
		_, ok := r.body[key]
		return ok
	}
	return r.url.Query().Has(key)
}

func intOf(r *request, pg *Pagination, key string) int {
	if pg.In == "body" {
		f, _ := r.body[key].(float64)
		return int(f)
	}
	n, _ := strconv.Atoi(r.url.Query().Get(key))
	return n
}

// lookup follows a dotted path into decoded JSON. Through a list it gathers
// the value from every element. An empty path is the value itself.
func lookup(v any, path string) any {
	if path == "" {
		return v
	}
	head, rest, _ := strings.Cut(path, ".")
	switch x := v.(type) {
	case map[string]any:
		// a key that itself has a dot ("@odata.nextLink")
		if whole, ok := x[path]; ok {
			return whole
		}
		return lookup(x[head], rest)
	case []any:
		if i, err := strconv.Atoi(head); err == nil {
			if i >= 0 && i < len(x) {
				return lookup(x[i], rest)
			}
			return nil
		}
		out := make([]any, 0, len(x))
		for _, item := range x {
			if got := lookup(item, path); got != nil {
				out = append(out, got)
			}
		}
		return out
	}
	return nil
}

// project keeps only the picked fields of an object, or of every object of a
// list. Without a pick the value is returned whole.
func project(v any, pick []string) any {
	if len(pick) == 0 {
		return v
	}
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = project(item, pick)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(pick))
		for _, p := range pick {
			if got := lookup(x, p); got != nil {
				out[p] = got
			}
		}
		return out
	}
	return v
}

// Raw sends a request the catalog has no operation for. The path is relative
// to the provider's base address and cannot leave its host.
func (c *Client) Raw(ctx context.Context, method, path string, query map[string]any, body map[string]any) (string, error) {
	out, err := c.raw(ctx, method, path, query, body)
	return c.scrub(out), c.clean(err)
}

func (c *Client) raw(ctx context.Context, method, path string, query map[string]any, body map[string]any) (string, error) {
	method = strings.ToUpper(method)
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE":
	default:
		return "", fmt.Errorf("method %q is not supported", method)
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return "", errors.New("path must start with one /")
	}
	if strings.ContainsAny(path, "?#\\") {
		return "", errors.New("put query parameters in query, not in the path")
	}
	pu, err := url.Parse(path)
	if err != nil || pu.Host != "" || pu.Scheme != "" {
		return "", errors.New("path is not a plain path")
	}
	for _, seg := range strings.Split(pu.Path, "/") {
		if seg == "." || seg == ".." {
			return "", errors.New("no . or .. in the path")
		}
	}
	_, u, err := c.resolve(pu.EscapedPath())
	if err != nil {
		return "", err
	}
	q := url.Values{}
	for k, v := range query {
		if list, ok := v.([]any); ok {
			for _, item := range list {
				if s, ok := scalar(item); ok {
					q.Add(k, s)
				}
			}
		} else if s, ok := scalar(v); ok {
			q.Set(k, s)
		}
	}
	u.RawQuery = q.Encode()
	r := &request{method: method, url: u, headers: map[string]string{}, form: c.P.Encoding == "form"}
	if body != nil && method != "GET" && method != "HEAD" {
		r.body = body
	}
	res, err := c.send(ctx, r)
	if err != nil {
		return "", err
	}
	data := decode(res.Body)
	if err := c.failure(res, data); err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(res.Body)) == 0 {
		return fmt.Sprintf("done (HTTP %d, no content)", res.Status), nil
	}
	if data != nil {
		return string(mustJSON(data)), nil
	}
	return string(res.Body), nil
}

// Test proves that the credentials work, with the provider's test request.
func (c *Client) Test(ctx context.Context) error {
	if c.P.Test == "" {
		return errors.New("this provider has no test request; try one of its read operations")
	}
	path, err := expandVars(c.P, c.Conn, c.P.Test)
	if err != nil {
		return err
	}
	var query map[string]any
	if p, q, ok := strings.Cut(path, "?"); ok {
		path = p
		vals, perr := url.ParseQuery(q)
		if perr != nil {
			return perr
		}
		query = map[string]any{}
		for k := range vals {
			query[k] = vals.Get(k)
		}
	}
	_, err = c.Raw(ctx, "GET", path, query, nil)
	return err
}
