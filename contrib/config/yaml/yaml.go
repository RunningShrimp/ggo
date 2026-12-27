// Package yaml decodes YAML 1.2 configuration into canonical JSON for core/spi.ConfigSource.
package yaml

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"gopkg.in/yaml.v3"
)

const (
	defaultMaxBytes    int64 = 4 << 20
	maxYAMLDepth             = 64
	maxAliasExpansions       = 1024
)

// DecodeToJSON parses a single YAML 1.2 document and encodes it as canonical JSON.
// Non-string map keys, duplicate keys, multi-document streams, and NaN/Inf floats are rejected.
func DecodeToJSON(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte("{}"), nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return []byte("{}"), nil
		}
		return nil, fmt.Errorf("yaml: decode: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("yaml: trailing document: %w", err)
		}
		return nil, errors.New("yaml: multiple documents are not supported")
	}
	budget := maxAliasExpansions
	if err := validateNode(&doc, 0, &budget, map[*yaml.Node]bool{}); err != nil {
		return nil, err
	}
	var raw any
	if err := doc.Decode(&raw); err != nil {
		return nil, fmt.Errorf("yaml: decode value: %w", err)
	}
	if raw == nil {
		return []byte("{}"), nil
	}
	norm, err := normalize(raw)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(norm)
	if err != nil {
		return nil, fmt.Errorf("yaml: marshal json: %w", err)
	}
	return out, nil
}

func validateNode(n *yaml.Node, depth int, budget *int, visiting map[*yaml.Node]bool) error {
	if n == nil {
		return nil
	}
	if depth > maxYAMLDepth {
		return errors.New("yaml: nesting depth limit exceeded")
	}
	switch n.Kind {
	case yaml.AliasNode:
		if n.Alias == nil {
			return errors.New("yaml: unresolved alias")
		}
		if visiting[n.Alias] {
			return errors.New("yaml: cyclic alias detected")
		}
		*budget--
		if *budget < 0 {
			return errors.New("yaml: alias expansion limit exceeded")
		}
		visiting[n.Alias] = true
		defer delete(visiting, n.Alias)
		return validateNode(n.Alias, depth+1, budget, visiting)
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if err := validateNode(c, depth+1, budget, visiting); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		if len(n.Content)%2 != 0 {
			return errors.New("yaml: malformed mapping node")
		}
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if err := validateKey(k, depth+1); err != nil {
				return err
			}
			if err := validateNode(v, depth+1, budget, visiting); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
	default:
		return fmt.Errorf("yaml: unsupported node kind %d", n.Kind)
	}
	return nil
}

func validateKey(k *yaml.Node, depth int) error {
	for steps := 0; k != nil && k.Kind == yaml.AliasNode; steps++ {
		if steps > maxYAMLDepth || depth+steps > maxYAMLDepth {
			return errors.New("yaml: alias depth limit exceeded in key")
		}
		k = k.Alias
	}
	if k == nil || k.Kind != yaml.ScalarNode {
		return errors.New("yaml: non-string map key is not allowed")
	}
	if k.Tag == "!!str" || k.Tag == "!!merge" {
		return nil
	}
	return fmt.Errorf("yaml: non-string map key %q (tag %s) is not allowed", k.Value, k.Tag)
}

func normalize(v any) (any, error) {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			n, err := normalize(val)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	case map[any]any:
		return nil, errors.New("yaml: non-string map key is not allowed")
	case []any:
		out := make([]any, len(tv))
		for i, val := range tv {
			n, err := normalize(val)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case float64:
		if math.IsNaN(tv) || math.IsInf(tv, 0) {
			return nil, fmt.Errorf("yaml: non-finite float %v is not allowed", tv)
		}
		return tv, nil
	default:
		return v, nil
	}
}

// Option configures a YAML file ConfigSource.
type Option func(*fileSource) error

// WithName overrides the source name reported by Name().
func WithName(name string) Option {
	return func(s *fileSource) error {
		if name == "" {
			return errors.New("yaml: empty source name")
		}
		s.name = name
		return nil
	}
}

// WithRoot confines file reads to dir using os.OpenRoot.
func WithRoot(dir string) Option {
	return func(s *fileSource) error {
		if dir == "" {
			return errors.New("yaml: empty root directory")
		}
		s.root = dir
		return nil
	}
}

// WithFile sets the YAML file path (relative to root when WithRoot is specified).
func WithFile(path string) Option {
	return func(s *fileSource) error {
		if path == "" {
			return errors.New("yaml: empty file path")
		}
		s.file = path
		return nil
	}
}

// WithMaxBytes bounds the maximum YAML file size read from disk.
func WithMaxBytes(n int64) Option {
	return func(s *fileSource) error {
		if n <= 0 {
			return errors.New("yaml: max bytes must be positive")
		}
		s.maxBytes = n
		return nil
	}
}

type fileSource struct {
	name     string
	root     string
	file     string
	maxBytes int64
}

// NewFileSource creates a static spi.ConfigSource that reads a YAML file and returns canonical JSON.
func NewFileSource(opts ...Option) (spi.ConfigSource, error) {
	s := &fileSource{name: "yaml-file", maxBytes: defaultMaxBytes}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("yaml: option[%d] is nil", i)
		}
		if err := opt(s); err != nil {
			return nil, err
		}
	}
	if s.file == "" {
		return nil, errors.New("yaml: file path is required")
	}
	return s, nil
}

func (s *fileSource) Name() string { return s.name }

func (s *fileSource) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return spi.ConfigEvent{}, err
		}
	}
	rootDir, rel := s.root, s.file
	if rootDir == "" {
		rootDir = filepath.Dir(s.file)
		rel = filepath.Base(s.file)
	}
	r, err := os.OpenRoot(rootDir)
	if err != nil {
		return spi.ConfigEvent{}, fmt.Errorf("yaml: open root %s: %w", rootDir, err)
	}
	defer func() { _ = r.Close() }()
	f, err := r.Open(rel)
	if err != nil {
		return spi.ConfigEvent{}, fmt.Errorf("yaml: open %s: %w", rel, err)
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, s.maxBytes+1))
	if err != nil {
		return spi.ConfigEvent{}, fmt.Errorf("yaml: read %s: %w", rel, err)
	}
	if int64(len(raw)) > s.maxBytes {
		return spi.ConfigEvent{}, fmt.Errorf("yaml: file %s exceeds max size %d", rel, s.maxBytes)
	}
	data, err := DecodeToJSON(raw)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	return spi.ConfigEvent{Data: data, Format: spi.FormatJSON}, nil
}

func (s *fileSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	return nil, nil
}

type wrappedSource struct {
	inner spi.ConfigSource
}

// WrapSource adapts any spi.ConfigSource so YAML events are normalized to FormatJSON
// while JSON events pass through unchanged.
func WrapSource(src spi.ConfigSource) (spi.ConfigSource, error) {
	if contract.IsNil(src) {
		return nil, errors.New("yaml: source must not be nil")
	}
	return &wrappedSource{inner: src}, nil
}

func (w *wrappedSource) Name() string { return w.inner.Name() }

func (w *wrappedSource) Load(ctx context.Context) (spi.ConfigEvent, error) {
	ev, err := w.inner.Load(ctx)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	return convertEvent(ev)
}

func (w *wrappedSource) Watch(ctx context.Context) (events <-chan spi.ConfigEvent, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		if recover() != nil {
			cancel()
			err = errors.New("yaml: source watch panic")
		}
	}()
	in, err := w.inner.Watch(ctx)
	if err != nil || in == nil {
		cancel()
		return nil, err
	}
	out := make(chan spi.ConfigEvent)
	var worker sync.WaitGroup
	worker.Go(func() {
		defer cancel()
		defer func() {
			if recover() != nil {
				slog.ErrorContext(ctx, "yaml: watch conversion panicked")
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-in:
				if !ok {
					return
				}
				conv, cerr := convertEvent(ev)
				if cerr != nil {
					// Preserve raw YAML format so downstream Watch rejects it and retains old config.
					conv = spi.ConfigEvent{Data: ev.Data, Format: spi.FormatYAML, Version: ev.Version}
				}
				select {
				case out <- conv:
				case <-ctx.Done():
					return
				}
			}
		}
	})
	// Closing out signals that conversion has finished, even on cancellation.
	context.AfterFunc(ctx, func() {
		worker.Wait()
		close(out)
	})
	return out, nil
}

func convertEvent(ev spi.ConfigEvent) (spi.ConfigEvent, error) {
	switch ev.Format {
	case spi.FormatJSON:
		return ev, nil
	case spi.FormatYAML:
		data, err := DecodeToJSON(ev.Data)
		if err != nil {
			return spi.ConfigEvent{}, err
		}
		return spi.ConfigEvent{Data: data, Format: spi.FormatJSON, Version: ev.Version}, nil
	default:
		return spi.ConfigEvent{}, fmt.Errorf("yaml: unsupported config format %d", ev.Format)
	}
}
