package contract

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
)

// AuthPolicy declares endpoint authentication policy; 0 (PolicyUnset) fails closed.
type AuthPolicy uint8

const (
	PolicyUnset AuthPolicy = iota
	PolicyPublic
	PolicyRequireAuth
	PolicyRequirePerm
)

func (p AuthPolicy) String() string {
	switch p {
	case PolicyPublic:
		return "public"
	case PolicyRequireAuth:
		return "auth"
	case PolicyRequirePerm:
		return "perm"
	default:
		return "unset"
	}
}

// AuthVerifier validates an HTTP request and returns the authenticated Principal.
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

// IsNilVerifier reports whether v is nil or holds a typed nil value.
func IsNilVerifier(v AuthVerifier) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

func validSchemeName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !ok && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// ValidateAuthScheme verifies s is well-formed and v is neither nil nor typed-nil.
func ValidateAuthScheme(s AuthScheme, v AuthVerifier) error {
	if IsNilVerifier(v) {
		return errors.New("contract: auth verifier must not be nil")
	}
	if !validSchemeName(s.Name) {
		return fmt.Errorf("contract: invalid auth scheme name %q", s.Name)
	}
	switch s.Type {
	case "http":
		if s.Scheme == "" {
			return fmt.Errorf("contract: http auth scheme %q requires Scheme", s.Name)
		}
	case "apiKey":
		if s.In == "" || s.HeaderName == "" {
			return fmt.Errorf("contract: apiKey auth scheme %q requires In and HeaderName", s.Name)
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
