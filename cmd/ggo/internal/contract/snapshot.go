// Package contract provides the OpenAPI 3.1.0 snapshot loader, diff, and route map.
package contract

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	OpenAPIVersion   = "3.1.0"
	MaxSnapshotBytes = 8 << 20
	Deadline         = 5 * time.Second
)

// Error reports contract validation or snapshot loading refusals.
type Error struct{ Msg string }

// Error returns the underlying refusal message.
func (e *Error) Error() string        { return e.Msg }
func refuse(f string, a ...any) error { return &Error{Msg: fmt.Sprintf(f, a...)} }

// LoadOptions configures root confinement and auth strictness when loading a snapshot.
type LoadOptions struct {
	Root                                        string
	AllowIncompleteAuth, RequireDeclaredSchemes bool
}

// RequestBody describes an OpenAPI 3.1 requestBody entry or local $ref.
type RequestBody struct {
	Ref      string `json:"$ref,omitempty"`
	Required bool   `json:"required,omitempty"`
	Content  map[string]struct {
		Schema json.RawMessage `json:"schema"`
	} `json:"content,omitempty"`
}

// Parameter describes an OpenAPI 3.1 parameter entry or local $ref.
type Parameter struct {
	Ref      string          `json:"$ref,omitempty"`
	Name     string          `json:"name,omitempty"`
	In       string          `json:"in,omitempty"`
	Required bool            `json:"required,omitempty"`
	Schema   json.RawMessage `json:"schema,omitempty"`
}

// Operation holds the subset of an OpenAPI 3.1 operation inspected by ggo.
type Operation struct {
	Tags        []string                   `json:"tags"`
	Security    []map[string][]string      `json:"security"`
	Responses   map[string]json.RawMessage `json:"responses"`
	RequestBody *RequestBody               `json:"requestBody"`
	Parameters  []Parameter                `json:"parameters"`
}

// Snapshot holds a parsed OpenAPI 3.1.0 document and indexed operations.
type Snapshot struct {
	resolver     schemaResolver
	OpenAPI      string                                `json:"openapi"`
	SourceDigest string                                `json:"x-source-digest,omitempty"`
	Info         struct{ Title, Version string }       `json:"info"`
	Paths        map[string]map[string]json.RawMessage `json:"paths"`
	Components   struct {
		SecuritySchemes map[string]struct{ Type string } `json:"securitySchemes"`
	} `json:"components"`
	Raw []byte                          `json:"-"`
	Ops map[string]map[string]Operation `json:"-"`
}

// Endpoint summarizes an operation's auth scheme, permissions, and success codes.
type Endpoint struct {
	Method       string   `json:"method"`
	Path         string   `json:"path"`
	Scheme       string   `json:"scheme,omitempty"`
	Perms        []string `json:"perms,omitempty"`
	SuccessCodes []string `json:"success_codes,omitempty"`
	Incomplete   string   `json:"incomplete,omitempty"`
}

// Security extracts a single supported OpenAPI security scheme and scopes.
func Security(sec []map[string][]string) (string, []string, bool) {
	if len(sec) == 0 {
		return "", nil, sec != nil
	}
	if len(sec) == 1 && len(sec[0]) == 1 {
		for k, v := range sec[0] {
			return k, v, strings.TrimSpace(k) != "" && v != nil
		}
	}
	return "", nil, false
}

// ResolveConfined resolves path and verifies it remains inside root when non-empty.
func ResolveConfined(root, path string) (string, string, error) {
	if path == "" {
		return "", "", fmt.Errorf("snapshot path is required")
	}
	if root == "" {
		abs, err := filepath.Abs(path)
		return filepath.Dir(abs), filepath.Base(abs), err
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", "", err
	}
	clean := filepath.Clean(path)
	if !filepath.IsAbs(path) && filepath.IsLocal(clean) {
		return rootReal, clean, nil
	}
	if filepath.IsAbs(path) {
		if r, err := filepath.Rel(rootAbs, clean); err == nil && filepath.IsLocal(r) {
			return rootReal, r, nil
		}
		if pr, err := filepath.EvalSymlinks(filepath.Dir(clean)); err == nil {
			if r, err := filepath.Rel(rootReal, filepath.Join(pr, filepath.Base(clean))); err == nil && filepath.IsLocal(r) {
				return rootReal, r, nil
			}
		}
	}
	return "", "", fmt.Errorf("snapshot path must stay within root")
}

func readSnapshot(path, root string, out any) ([]byte, fs.FileInfo, error) {
	dir, rel, err := ResolveConfined(root, path)
	if err != nil {
		return nil, nil, err
	}
	osRoot, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = osRoot.Close() }()
	f, err := osRoot.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, refuse("snapshot not readable: %v", err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > MaxSnapshotBytes {
		return nil, nil, fmt.Errorf("snapshot must be a regular file <= %d bytes", MaxSnapshotBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, MaxSnapshotBytes+1))
	if err != nil || len(raw) > MaxSnapshotBytes {
		return nil, nil, refuse("snapshot exceeded %d bytes", MaxSnapshotBytes)
	}
	if err := decodeObject(raw, out); err != nil || !json.Valid(raw) {
		return nil, nil, refuse("invalid JSON in %s", path)
	}
	return raw, fi, nil
}

// Load reads, validates, and indexes an OpenAPI 3.1.0 snapshot file.
func Load(path string, opt LoadOptions) (*Snapshot, []Endpoint, fs.FileInfo, error) {
	start := time.Now()
	var doc Snapshot
	raw, fi, err := readSnapshot(path, opt.Root, &doc)
	if err != nil {
		return nil, nil, nil, err
	}
	if time.Since(start) > Deadline || doc.OpenAPI != OpenAPIVersion || doc.Paths == nil {
		return nil, nil, nil, refuse("requires OpenAPI %s and paths within %s", OpenAPIVersion, Deadline)
	}
	doc.Raw, doc.Ops = raw, map[string]map[string]Operation{}
	eps := []Endpoint{}
	for p, item := range doc.Paths {
		ops := map[string]Operation{}
		for key, opRaw := range item {
			skipKeys := []string{"$ref", "summary", "description", "servers", "parameters"}
			if slices.Contains(skipKeys, key) || strings.HasPrefix(key, "x-") {
				continue
			}
			m := strings.ToUpper(key)
			var op Operation
			if err := json.Unmarshal(opRaw, &op); err != nil && !opt.AllowIncompleteAuth {
				return nil, nil, nil, refuse("%s %s invalid operation: %v", m, p, err)
			}
			ops[m] = op
			ep := Endpoint{Method: m, Path: p}
			scheme, perms, ok := Security(op.Security)
			_, declared := doc.Components.SecuritySchemes[scheme]
			switch {
			case !ok && !opt.AllowIncompleteAuth:
				return nil, nil, nil, refuse("%s %s missing or ambiguous security", m, p)
			case !ok:
				ep.Incomplete = "missing or ambiguous security requirements"
			case scheme != "" && (opt.RequireDeclaredSchemes || doc.Components.SecuritySchemes != nil) && !declared:
				if !opt.AllowIncompleteAuth {
					return nil, nil, nil, refuse("%s %s undeclared scheme %q", m, p, scheme)
				}
				ep.Incomplete = fmt.Sprintf("undeclared scheme %q", scheme)
			default:
				ep.Scheme, ep.Perms = scheme, slices.Clone(perms)
				slices.Sort(ep.Perms)
			}
			for code := range op.Responses {
				if st, e := strconv.Atoi(code); e == nil && len(code) == 3 && st >= 200 && st < 300 {
					ep.SuccessCodes = append(ep.SuccessCodes, code)
				}
			}
			slices.Sort(ep.SuccessCodes)
			eps = append(eps, ep)
		}
		if len(ops) > 0 {
			doc.Ops[p] = ops
		}
	}
	slices.SortFunc(eps, func(a, b Endpoint) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})
	if time.Since(start) > Deadline {
		return nil, nil, nil, refuse("exceeded %s deadline", Deadline)
	}
	return &doc, eps, fi, nil
}
