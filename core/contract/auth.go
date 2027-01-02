package contract

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
)

// AuthPolicy declares endpoint authentication policy; 0 (PolicyUnset) fails closed.
type AuthPolicy uint8

// Endpoint authentication policy values; PolicyUnset (0) fails closed.
const (
	PolicyUnset AuthPolicy = iota
	PolicyPublic
	PolicyRequireAuth
	PolicyRequirePerm
)

// AuthVerifier validates an HTTP request and returns the authenticated Principal.
// Deprecated for non-HTTP transports. Use Authenticator for new integrations
// and HTTPAuthAdapter to bridge existing HTTP verifiers.
type AuthVerifier interface {
	Verify(ctx context.Context, r *http.Request) (Principal, error)
}

// AuthScheme describes an authentication scheme paired with an AuthVerifier.
type AuthScheme struct {
	Name        string
	Type        string // "apiKey" or "http"
	Scheme      string // e.g. "bearer" when Type == "http"
	In          string // e.g. "header" when Type == "apiKey"
	HeaderName  string // e.g. "X-API-Key" when Type == "apiKey"
	Description string
}

// IsNil reports whether v is nil or an interface holding a typed nil value.
func IsNil(v any) bool {
	if v == nil {
		return true
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	}
	return false
}

func validSchemeName(name string) bool {
	return name != "" && strings.IndexFunc(name, func(r rune) bool {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		return !(isAlnum || r == '.' || r == '_' || r == '-')
	}) == -1
}

// ValidateAuthScheme verifies s is well-formed and v is neither nil nor typed-nil.
func ValidateAuthScheme(s AuthScheme, v AuthVerifier) error {
	if IsNil(v) {
		return errors.New("contract: auth verifier must not be nil")
	}
	name := strings.TrimSpace(s.Name)
	if name != s.Name || !validSchemeName(name) {
		return fmt.Errorf("contract: invalid auth scheme name %q", s.Name)
	}
	switch strings.TrimSpace(s.Type) {
	case "http":
		if strings.TrimSpace(s.Scheme) == "" {
			return fmt.Errorf("contract: http auth scheme %q requires Scheme", s.Name)
		}
	case "apiKey":
		in := strings.TrimSpace(s.In)
		if (in != "header" && in != "query" && in != "cookie") || strings.TrimSpace(s.HeaderName) == "" {
			return fmt.Errorf("contract: apiKey auth scheme %q requires In (header|query|cookie) and HeaderName", s.Name)
		}
	default:
		return fmt.Errorf("contract: auth scheme %q requires type apiKey or http, got %q", s.Name, s.Type)
	}
	return nil
}

// RegisterAuthScheme validates and inserts (s, v) into registry, rejecting duplicate names.
func RegisterAuthScheme(registry map[string]AuthVerifier, s AuthScheme, v AuthVerifier) error {
	if registry == nil {
		return errors.New("contract: auth scheme registry must not be nil")
	}
	if err := ValidateAuthScheme(s, v); err != nil {
		return err
	}
	if _, exists := registry[s.Name]; exists {
		return fmt.Errorf("contract: duplicate auth scheme name %q", s.Name)
	}
	registry[s.Name] = v
	return nil
}

// Credentials carries sensitive authentication input. Metadata keys are lowercase.
type Credentials struct {
	Scheme, Token string
	Metadata      map[string][]string
	RemoteAddr    string
	TLS           *tls.ConnectionState
}

// Get returns the first metadata value for key using case-insensitive matching.
func (c Credentials) Get(key string) string {
	lk := strings.ToLower(key)
	if values := c.Metadata[lk]; len(values) > 0 {
		return values[0]
	}
	for _, k := range slices.Sorted(maps.Keys(c.Metadata)) {
		if strings.EqualFold(k, lk) && len(c.Metadata[k]) > 0 {
			return c.Metadata[k][0]
		}
	}
	return ""
}

// Authenticator validates transport-agnostic credentials and returns a Principal.
type Authenticator interface {
	Authenticate(context.Context, Credentials) (Principal, error)
}

type legacyAuth struct{ AuthVerifier }

// HTTPAuthAdapter wraps an HTTP AuthVerifier as a transport-agnostic Authenticator.
func HTTPAuthAdapter(v AuthVerifier) Authenticator {
	if IsNil(v) {
		return nil
	}
	return legacyAuth{v}
}

func (v legacyAuth) Authenticate(ctx context.Context, c Credentials) (Principal, error) {
	if ctx == nil {
		return Principal{}, errors.New("contract: nil context")
	}
	r := &http.Request{
		URL:        &url.URL{Path: "/"},
		Header:     make(http.Header, len(c.Metadata)),
		RemoteAddr: c.RemoteAddr,
		TLS:        c.TLS,
	}
	for _, k := range slices.Sorted(maps.Keys(c.Metadata)) {
		for _, val := range c.Metadata[k] {
			r.Header.Add(k, val)
		}
	}
	if c.Token != "" && c.Scheme != "" && r.Header.Get("Authorization") == "" {
		r.Header.Set("Authorization", c.Scheme+" "+c.Token)
	}
	return v.Verify(ctx, r.WithContext(ctx))
}

type httpAuth struct {
	Authenticator
	scheme string
}

// AuthenticatorToHTTP wraps an Authenticator as an HTTP AuthVerifier.
func AuthenticatorToHTTP(a Authenticator, scheme string) AuthVerifier {
	if IsNil(a) {
		return nil
	}
	return httpAuth{a, strings.ToLower(strings.TrimSpace(scheme))}
}

func (a httpAuth) Verify(ctx context.Context, r *http.Request) (Principal, error) {
	if ctx == nil {
		return Principal{}, errors.New("contract: nil context")
	}
	if r == nil {
		return Principal{}, errors.New("contract: nil request")
	}
	c := Credentials{
		Metadata:   make(map[string][]string, len(r.Header)),
		RemoteAddr: r.RemoteAddr,
		TLS:        r.TLS,
	}
	for k, vs := range r.Header {
		lk := strings.ToLower(k)
		c.Metadata[lk] = append(c.Metadata[lk], vs...)
	}
	if raw := strings.TrimSpace(c.Get("authorization")); raw != "" {
		scheme, token, ok := strings.Cut(raw, " ")
		c.Scheme = strings.ToLower(scheme)
		if ok && (a.scheme == "" || c.Scheme == a.scheme) {
			c.Token = strings.TrimSpace(token)
		}
	} else if a.scheme != "" {
		c.Scheme = a.scheme
	}
	return a.Authenticate(ctx, c)
}
