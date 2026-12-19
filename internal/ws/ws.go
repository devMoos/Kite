// Package ws is a small WebSocket (RFC 6455) connection: enough for a bot to
// hold a chat service's event stream open. It sends and receives whole text
// messages, answers pings, and refuses messages over a size limit. Accept is
// the server side, used by tests.
package ws

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opContinue = 0
	opText     = 1
	opBinary   = 2
	opClose    = 8
	opPing     = 9
	opPong     = 10
)

// CloseError is returned by Read when the other side closed the connection.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("websocket closed (%d)", e.Code)
	}
	return fmt.Sprintf("websocket closed (%d): %s", e.Code, e.Reason)
}

// Conn is an open connection. One goroutine may read while others write.
type Conn struct {
	// MaxMessage is the largest message Read accepts (default 16 MiB).
	MaxMessage int
	// IdleTimeout, when set, fails Read if nothing at all arrives for that
	// long, pings and pongs included.
	IdleTimeout time.Duration

	c      net.Conn
	br     *bufio.Reader
	client bool
	wmu    sync.Mutex
	once   sync.Once
}

func accept(key string) string {
	h := sha1.Sum([]byte(key + guid))
	return base64.StdEncoding.EncodeToString(h[:])
}

// Dial opens a connection to a ws:// or wss:// address.
func Dial(ctx context.Context, address string, header http.Header) (*Conn, error) {
	u, err := url.Parse(address)
	if err != nil {
		return nil, errors.New("websocket: bad address")
	}
	secure := false
	switch u.Scheme {
	case "wss", "https":
		secure = true
	case "ws", "http":
	default:
		return nil, fmt.Errorf("websocket: scheme %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		host = net.JoinHostPort(u.Hostname(), map[bool]string{true: "443", false: "80"}[secure])
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(30 * time.Second)
	}
	nc, err := dialVia(ctx, u, host, deadline)
	if err != nil {
		return nil, fmt.Errorf("websocket: %v", err)
	}
	if secure {
		tc := tls.Client(nc, &tls.Config{ServerName: u.Hostname(), NextProtos: []string{"http/1.1"}, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, fmt.Errorf("websocket: %v", err)
		}
		nc = tc
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		nc.Close()
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString(raw)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	var req strings.Builder
	fmt.Fprintf(&req, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n", path, u.Host, key)
	for k, vs := range header {
		for _, v := range vs {
			if strings.ContainsAny(k+v, "\r\n") {
				nc.Close()
				return nil, errors.New("websocket: bad header")
			}
			fmt.Fprintf(&req, "%s: %s\r\n", k, v)
		}
	}
	req.WriteString("\r\n")
	if _, err := io.WriteString(nc, req.String()); err != nil {
		nc.Close()
		return nil, fmt.Errorf("websocket: %v", err)
	}
	br := bufio.NewReader(nc)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("websocket: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") ||
		resp.Header.Get("Sec-WebSocket-Accept") != accept(key) {
		nc.Close()
		return nil, fmt.Errorf("websocket: the server did not accept the connection (HTTP %d)", resp.StatusCode)
	}
	_ = nc.SetDeadline(time.Time{})
	return &Conn{c: nc, br: br, client: true}, nil
}

// Proxy picks the proxy for an address, as HTTPS_PROXY, HTTP_PROXY and
// NO_PROXY say. A variable so tests can point it elsewhere: the standard
// function reads the environment only once.
var Proxy = http.ProxyFromEnvironment

// dialVia opens a TCP connection to host, through an HTTP CONNECT tunnel when
// a proxy is set: a bot behind a company proxy otherwise cannot reach the
// chat service at all, while its plain HTTPS calls already go through.
func dialVia(ctx context.Context, u *url.URL, host string, deadline time.Time) (net.Conn, error) {
	scheme := map[bool]string{true: "https", false: "http"}[u.Scheme == "wss" || u.Scheme == "https"]
	pu, err := Proxy(&http.Request{URL: &url.URL{Scheme: scheme, Host: host}})
	if err != nil {
		return nil, err
	}
	var d net.Dialer
	if pu == nil {
		nc, err := d.DialContext(ctx, "tcp", host)
		if err == nil {
			_ = nc.SetDeadline(deadline)
		}
		return nc, err
	}
	phost := pu.Host
	if pu.Port() == "" {
		phost = net.JoinHostPort(pu.Hostname(), map[bool]string{true: "443", false: "80"}[pu.Scheme == "https"])
	}
	nc, err := d.DialContext(ctx, "tcp", phost)
	if err != nil {
		return nil, err
	}
	_ = nc.SetDeadline(deadline)
	if pu.Scheme == "https" {
		tc := tls.Client(nc, &tls.Config{ServerName: pu.Hostname(), MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			nc.Close()
			return nil, err
		}
		nc = tc
	}
	if err := connect(nc, pu, host); err != nil {
		nc.Close()
		return nil, err
	}
	return nc, nil
}

// connect asks the proxy on nc for a tunnel to host.
func connect(nc net.Conn, pu *url.URL, host string) error {
	req := "CONNECT " + host + " HTTP/1.1\r\nHost: " + host + "\r\n"
	if pu.User != nil {
		pass, _ := pu.User.Password()
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(pu.User.Username()+":"+pass)) + "\r\n"
	}
	if _, err := io.WriteString(nc, req+"\r\n"); err != nil {
		return err
	}
	br := bufio.NewReader(nc)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the proxy refused the tunnel (HTTP %d)", resp.StatusCode)
	}
	if br.Buffered() > 0 { // bytes the proxy sent past its answer would be lost
		return errors.New("the proxy sent data before the tunnel opened")
	}
	return nil
}

// Accept turns an HTTP request into the server side of a connection.
func Accept(w http.ResponseWriter, r *http.Request) (*Conn, error) {
	key := r.Header.Get("Sec-WebSocket-Key")
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || key == "" {
		http.Error(w, "not a websocket request", http.StatusBadRequest)
		return nil, errors.New("websocket: not an upgrade request")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "cannot upgrade", http.StatusInternalServerError)
		return nil, errors.New("websocket: cannot take over the connection")
	}
	nc, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(nc, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept(key)); err != nil {
		nc.Close()
		return nil, err
	}
	return &Conn{c: nc, br: rw.Reader}, nil
}

// frame reads one frame; room is how many payload bytes are still allowed.
func (c *Conn) frame(room int) (fin bool, op byte, payload []byte, err error) {
	if c.IdleTimeout > 0 {
		_ = c.c.SetReadDeadline(time.Now().Add(c.IdleTimeout))
	}
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0f
	if h[0]&0x70 != 0 {
		return false, 0, nil, errors.New("websocket: an extension nobody asked for")
	}
	masked := h[1]&0x80 != 0
	n := uint64(h[1] & 0x7f)
	control := op >= 8
	if control && (n > 125 || !fin) {
		return false, 0, nil, errors.New("websocket: bad control frame")
	}
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = binary.BigEndian.Uint64(b[:])
	}
	if !control && n > uint64(room) {
		_ = c.write(opClose, []byte{0x03, 0xf1}) // 1009: too big
		return false, 0, nil, errors.New("websocket: the message is over the size limit")
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.br, mask[:]); err != nil {
			return
		}
	} else if !c.client {
		return false, 0, nil, errors.New("websocket: a client frame without a mask")
	}
	if masked && c.client { // RFC 6455 5.1: a client must fail on a masked server frame
		return false, 0, nil, errors.New("websocket: a server frame with a mask")
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i&3]
		}
	}
	return
}

// Read returns the next message. Pings are answered on the way. When the
// other side closes, the error is a *CloseError.
func (c *Conn) Read() ([]byte, error) {
	limit := c.MaxMessage
	if limit <= 0 {
		limit = 16 << 20
	}
	var msg []byte
	open := false
	for {
		fin, op, p, err := c.frame(limit - len(msg))
		if err != nil {
			return nil, err
		}
		switch op {
		case opPing:
			if err := c.write(opPong, p); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			ce := &CloseError{Code: 1005}
			if len(p) >= 2 {
				ce.Code, ce.Reason = int(binary.BigEndian.Uint16(p)), string(p[2:])
				_ = c.write(opClose, p[:2])
			} else {
				_ = c.write(opClose, nil)
			}
			c.shut()
			return nil, ce
		case opContinue:
			if !open {
				return nil, errors.New("websocket: a continuation of nothing")
			}
			msg = append(msg, p...)
		case opText, opBinary:
			if open {
				return nil, errors.New("websocket: a new message inside another")
			}
			open, msg = true, p
		default:
			return nil, fmt.Errorf("websocket: unknown frame type %d", op)
		}
		if fin {
			return msg, nil
		}
	}
}

func (c *Conn) write(op byte, p []byte) error {
	buf := make([]byte, 0, 14) // the header; append makes room for the payload
	buf = append(buf, 0x80|op)
	mb := byte(0)
	if c.client {
		mb = 0x80
	}
	switch {
	case len(p) < 126:
		buf = append(buf, mb|byte(len(p)))
	case len(p) <= 0xffff:
		buf = append(buf, mb|126, byte(len(p)>>8), byte(len(p)))
	default:
		buf = append(buf, mb|127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(len(p)))
	}
	if c.client {
		var mask [4]byte
		if _, err := rand.Read(mask[:]); err != nil {
			return err
		}
		buf = append(buf, mask[:]...)
		at := len(buf)
		buf = append(buf, p...)
		for i := range p {
			buf[at+i] ^= mask[i&3]
		}
	} else {
		buf = append(buf, p...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	_, err := c.c.Write(buf)
	return err
}

// WriteText sends one text message.
func (c *Conn) WriteText(p []byte) error { return c.write(opText, p) }

// Ping sends a ping; the answer is consumed by Read.
func (c *Conn) Ping() error { return c.write(opPing, nil) }

func (c *Conn) shut() { c.once.Do(func() { c.c.Close() }) }

// Close says goodbye with a status code and closes the connection. It is
// safe to call more than once and while another goroutine reads.
func (c *Conn) Close(code int) error {
	if code > 0 {
		_ = c.write(opClose, []byte{byte(code >> 8), byte(code)})
	}
	c.shut()
	return nil
}
