package auditexport

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"
)

// A syslog collector gets the chain as RFC 5424 messages over TCP, one per
// chain entry and one for the signed head, framed by octet counting
// (RFC 6587, the framing of RFC 5425). The message is the JSON line an
// export file would hold. Facility 13 is "log audit", severity 6 "info".
//
// Unlike a file or a POST, a collector keeps what it was sent, so after the
// first copy only the entries it does not have yet are sent. TCP syslog has
// no answer from the collector: a copy counts as sent when every byte was
// written and the connection closed without an error.
const (
	syslogPRI     = 13*8 + 6
	syslogPort    = "514"
	syslogTLSPort = "6514"
)

// isSyslog reports whether the place is a syslog collector.
func isSyslog(to string) (*url.URL, bool) {
	u, err := url.Parse(to)
	if err != nil || (u.Scheme != "syslog" && u.Scheme != "syslog+tls") || u.Hostname() == "" {
		return nil, false
	}
	return u, true
}

// syslogTLS is how the collector is checked; tests replace it.
var syslogTLS = func(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

func deliverSyslog(ctx context.Context, u *url.URL, body []byte, head *Head) error {
	host, port := u.Hostname(), u.Port()
	secure := u.Scheme == "syslog+tls"
	if !secure {
		if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("the syslog address must be syslog+tls (plain syslog is accepted only for this machine)")
		}
	}
	if port == "" {
		if port = syslogPort; secure {
			port = syslogTLSPort
		}
	}
	ctx, done := context.WithTimeout(ctx, 2*time.Minute)
	defer done()
	addr := net.JoinHostPort(host, port)
	var conn net.Conn
	var err error
	if secure {
		conn, err = (&tls.Dialer{Config: syslogTLS(host)}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	name, _ := os.Hostname()
	if name == "" {
		name = "-"
	}
	prefix := fmt.Sprintf("<%d>1 %s %s kite %d audit - ", syslogPRI, head.Time.UTC().Format(time.RFC3339), name, os.Getpid())
	var out bytes.Buffer
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		fmt.Fprintf(&out, "%d %s", len(prefix)+len(line), prefix)
		out.Write(line)
	}
	if _, err := conn.Write(out.Bytes()); err != nil {
		_ = conn.Close()
		return err
	}
	return conn.Close()
}
