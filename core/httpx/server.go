package httpx

import (
	"cmp"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"time"
)

func serverTimeout(d time.Duration, set func(*http.Server)) Option {
	return func(s *Server) error {
		if d < 0 {
			return errors.New("httpx: negative server timeout")
		}
		set(s.srv)
		return nil
	}
}
func WithReadHeaderTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) {
		s.ReadHeaderTimeout = cmp.Or(d, time.Duration(-1)) // zero in net/http would inherit ReadTimeout
	})
}
func WithReadTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.ReadTimeout = d })
}
func WithWriteTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.WriteTimeout = d })
}
func WithIdleTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.IdleTimeout = d })
}
func WithListener(ln net.Listener) Option {
	return withNonNil("WithListener", ln, func(s *Server) { s.listener = ln })
}
func WithTLSConfig(cfg *tls.Config) Option {
	return func(s *Server) error {
		if cfg == nil {
			return errors.New("httpx: WithTLSConfig requires non-nil value")
		}
		if cfg.MinVersion != 0 && cfg.MinVersion < tls.VersionTLS12 {
			return errors.New("httpx: WithTLSConfig requires MinVersion >= TLS 1.2")
		}
		c := cfg.Clone()
		if c.MinVersion == 0 {
			c.MinVersion = tls.VersionTLS12
		}
		s.srv.TLSConfig = c
		return nil
	}
}
func WithH2C(enabled bool) Option {
	return func(s *Server) error {
		p := new(http.Protocols)
		p.SetHTTP1(true)
		p.SetHTTP2(true)
		p.SetUnencryptedHTTP2(enabled)
		s.srv.Protocols = p
		return nil
	}
}
