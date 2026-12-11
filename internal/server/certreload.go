package server

import (
	"crypto/tls"
	"os"
	"sync"
	"time"
)

// CertReloader serves a TLS certificate from two PEM files and reads them
// again when either changes, so a renewed certificate is picked up without a
// restart. A pair that does not load (a renewal caught half-written) is
// ignored: the last good certificate stays in use.
type CertReloader struct {
	certFile, keyFile string

	mu      sync.Mutex
	cert    *tls.Certificate
	stamp   [2]time.Time
	checked time.Time
}

// NewCertReloader loads the pair once and fails when it is not usable.
func NewCertReloader(certFile, keyFile string) (*CertReloader, error) {
	c := &CertReloader{certFile: certFile, keyFile: keyFile}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	c.cert, c.stamp, c.checked = &cert, c.stamps(), time.Now()
	return c, nil
}

func (c *CertReloader) stamps() (out [2]time.Time) {
	for i, f := range []string{c.certFile, c.keyFile} {
		if st, err := os.Stat(f); err == nil {
			out[i] = st.ModTime()
		}
	}
	return out
}

// GetCertificate is tls.Config.GetCertificate. The files are looked at no
// more than once a second.
func (c *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.checked) >= time.Second {
		c.checked = time.Now()
		if now := c.stamps(); now != c.stamp {
			if cert, err := tls.LoadX509KeyPair(c.certFile, c.keyFile); err == nil {
				c.cert, c.stamp = &cert, now
			}
		}
	}
	return c.cert, nil
}

// TLSConfig is the server configuration that uses the reloader.
func (c *CertReloader) TLSConfig() *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.GetCertificate}
}
