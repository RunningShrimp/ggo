package core

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// WithAuthScheme 把 OpenAPI 安全方案与校验器成对注册。命名模式与
// WithAuthVerifier、WithSecuritySchemes 互斥，受保护端点必须显式选择方案。
func WithAuthScheme(s SecurityScheme, v AuthVerifier) Option {
	return func(a *App) error {
		if nilVerifier(v) {
			return errors.New("core: WithAuthScheme requires a non-nil verifier")
		}
		// OpenAPI components 的键名约束。只在启动期校验。
		if ok, _ := regexp.MatchString(`^[a-zA-Z0-9._-]+$`, s.Name); !ok {
			return fmt.Errorf("core: invalid security scheme name %q", s.Name)
		}
		if err := validateSecuritySchemes([]SecurityScheme{s}); err != nil {
			return err
		}
		// SecurityScheme 暂无 OAuth flows 和 OpenID discovery URL 字段。
		if s.Type == "oauth2" || s.Type == "openIdConnect" {
			return fmt.Errorf("core: WithAuthScheme requires apiKey or http, got %q", s.Type)
		}
		if a.namedAuth == nil {
			a.namedAuth = make(map[string]AuthVerifier)
		}
		if _, exists := a.namedAuth[s.Name]; exists {
			return fmt.Errorf("core: duplicate security scheme name %q", s.Name)
		}
		a.namedAuth[s.Name] = v
		a.securitySchemes = append(a.securitySchemes, s)
		return nil
	}
}

// 接口中的有类型 nil 同样不能用作校验器。
func nilVerifier(v AuthVerifier) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

// UseAuthScheme 为 RequireAuth 或 RequirePerm 端点选择唯一的命名方案。
func UseAuthScheme(name string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("UseAuthScheme requires a name")
		}
		if e.authScheme != "" {
			return errors.New("multiple UseAuthScheme options")
		}
		e.authScheme = name
		return nil
	}}
}

// bindAuth 在路由选项全部生效后执行一次。请求期间只调用已选定的校验器。
func (a *App) bindAuth(e *endpoint) error {
	if e.meta.AuthPolicy != PolicyRequireAuth.String() && e.meta.AuthPolicy != PolicyRequirePerm.String() {
		if e.authScheme != "" {
			return errors.New("UseAuthScheme requires RequireAuth or RequirePerm")
		}
		return nil
	}
	if e.authScheme == "" {
		if a.namedAuth != nil {
			return errors.New("protected endpoint requires UseAuthScheme")
		}
		e.verifier = a.auth
		return nil
	}
	v, ok := a.namedAuth[e.authScheme]
	if !ok {
		return fmt.Errorf("unknown auth scheme %q", e.authScheme)
	}
	e.verifier = v
	return nil
}
