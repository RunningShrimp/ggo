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
	"go.yaml.in/yaml/v3"
)

const (
	defaultMaxBytes    int64 = 4 << 20
	maxExpandedBytes   int64 = 8 << 20
	maxYAMLNodes             = 50_000
	maxYAMLDepth             = 64
	maxAliasExpansions       = 1024
)

type nodeBudget struct {
	aliases       int
	nodes         int
	expandedBytes int64
	visiting      map[*yaml.Node]bool
}

func (b *nodeBudget) visit(n *yaml.Node) error {
	b.nodes++
	if b.nodes > maxYAMLNodes {
		return errors.New("yaml: node count limit exceeded")
	}
	if n.Kind == yaml.ScalarNode {
		b.expandedBytes += int64(len(n.Value))
		if b.expandedBytes > maxExpandedBytes {
			return errors.New("yaml: expanded scalar size limit exceeded")
		}
	}
	return nil
}

// DecodeToJSON parses a single YAML 1.2 document and encodes it as canonical JSON.
// Non-string map keys, duplicate keys, multi-document streams, NaN/Inf floats,
// oversized inputs, and anchor/alias expansion bombs are rejected.
func DecodeToJSON(data []byte) ([]byte, error) {
	return decodeToJSON(data, defaultMaxBytes)
}

func decodeToJSON(data []byte, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = defaultMaxBytes
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("yaml: input exceeds max size %d", maxBytes)
	}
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
	budget := &nodeBudget{
		aliases:  maxAliasExpansions,
		visiting: map[*yaml.Node]bool{},
	}
	if err := validateNode(&doc, 0, budget); err != nil {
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

func validateNode(n *yaml.Node, depth int, b *nodeBudget) error {
	if n == nil {
		return nil
	}
	if depth > maxYAMLDepth {
		return errors.New("yaml: nesting depth limit exceeded")
	}
	if err := b.visit(n); err != nil {
		return err
	}
	switch n.Kind {
	case yaml.AliasNode:
		if n.Alias == nil {
			return errors.New("yaml: unresolved alias")
		}
		if b.visiting[n.Alias] {
			return errors.New("yaml: cyclic alias detected")
		}
		b.aliases--
		if b.aliases < 0 {
			return errors.New("yaml: alias expansion limit exceeded")
		}
		b.visiting[n.Alias] = true
		defer delete(b.visiting, n.Alias)
		return validateNode(n.Alias, depth+1, b)
	case yaml.DocumentNode, yaml.SequenceNode:
		for _, c := range n.Content {
			if err := validateNode(c, depth+1, b); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		if len(n.Content)%2 != 0 {
			return errors.New("yaml: malformed mapping node")
		}
		for i := 0; i < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if err := validateKey(k, depth+1, b); err != nil {
				return err
			}
			if err := validateNode(v, depth+1, b); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
	default:
		return fmt.Errorf("yaml: unsupported node kind %d", n.Kind)
	}
	return nil
}

func validateKey(k *yaml.Node, depth int, b *nodeBudget) error {
	var seen []*yaml.Node
	defer func() {
		for _, n := range seen {
			delete(b.visiting, n)
		}
	}()
	for steps := 0; k != nil && k.Kind == yaml.AliasNode; steps++ {
		if steps > maxYAMLDepth || depth+steps > maxYAMLDepth {
			return errors.New("yaml: alias depth limit exceeded in key")
		}
		if k.Alias == nil {
			return errors.New("yaml: unresolved alias in key")
		}
		if b.visiting[k.Alias] {
			return errors.New("yaml: cyclic alias detected in key")
		}
		b.aliases--
		if b.aliases < 0 {
			return errors.New("yaml: alias expansion limit exceeded")
		}
		if err := b.visit(k); err != nil {
			return err
		}
		b.visiting[k.Alias] = true
		seen = append(seen, k.Alias)
		k = k.Alias
	}
	if k == nil || k.Kind != yaml.ScalarNode {
		return errors.New("yaml: non-string map key is not allowed")
	}
	if err := b.visit(k); err != nil {
		return err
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
	return contract.CheckedOption(name != "", "yaml: empty source name", func(s *fileSource) { s.name = name })
}

// WithRoot confines file reads to dir using os.OpenRoot.
func WithRoot(dir string) Option {
	return contract.CheckedOption(dir != "", "yaml: empty root directory", func(s *fileSource) { s.root = dir })
}

// WithFile sets the YAML file path (relative to root when WithRoot is specified).
func WithFile(path string) Option {
	return contract.CheckedOption(path != "", "yaml: empty file path", func(s *fileSource) { s.file = path })
}

// WithMaxBytes bounds the maximum YAML file size read from disk.
func WithMaxBytes(n int64) Option {
	return contract.CheckedOption(n > 0, "yaml: max bytes must be positive", func(s *fileSource) { s.maxBytes = n })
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

// Name returns the configured file source name.
func (s *fileSource) Name() string { return s.name }

// Load reads and decodes the configured YAML file into canonical JSON.
func (s *fileSource) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if ctx == nil {
		return spi.ConfigEvent{}, errors.New("yaml: Load requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return spi.ConfigEvent{}, err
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
	raw, err := readRegularFile(r, rel, s.maxBytes)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	data, err := decodeToJSON(raw, s.maxBytes)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	return spi.ConfigEvent{Data: data, Format: spi.FormatJSON}, nil
}

func readRegularFile(root *os.Root, rel string, maxBytes int64) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, fmt.Errorf("yaml: open %s: %w", rel, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("yaml: stat %s: %w", rel, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("yaml: %s is not a regular file", rel)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("yaml: file %s exceeds max size %d", rel, maxBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("yaml: read %s: %w", rel, err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("yaml: file %s exceeds max size %d", rel, maxBytes)
	}
	if int64(len(raw)) != info.Size() {
		return nil, fmt.Errorf("yaml: file %s size changed during read", rel)
	}
	return raw, nil
}

// Watch returns nil, nil because static file sources do not push updates.
func (s *fileSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	return nil, nil
}

type wrappedSource struct {
	inner spi.ConfigSource
}

// WrapSource adapts any spi.ConfigSource so YAML events are normalized to FormatJSON
// while JSON events pass through unchanged. Events larger than defaultMaxBytes are rejected.
func WrapSource(src spi.ConfigSource) (spi.ConfigSource, error) {
	if contract.IsNil(src) {
		return nil, errors.New("yaml: source must not be nil")
	}
	return &wrappedSource{inner: src}, nil
}

// Name returns the wrapped source's name.
func (w *wrappedSource) Name() string { return w.inner.Name() }

// Load reads from the inner source and normalizes YAML events to FormatJSON.
func (w *wrappedSource) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if ctx == nil {
		return spi.ConfigEvent{}, errors.New("yaml: Load requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return spi.ConfigEvent{}, err
	}
	ev, err := w.inner.Load(ctx)
	if err != nil {
		return spi.ConfigEvent{}, err
	}
	return convertEvent(ev)
}

// Watch subscribes to the inner source and converts YAML events to FormatJSON.
func (w *wrappedSource) Watch(ctx context.Context) (events <-chan spi.ConfigEvent, err error) {
	if ctx == nil {
		return nil, errors.New("yaml: Watch requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
					slog.ErrorContext(ctx, "yaml: config event conversion failed",
						"version", ev.Version, "format", ev.Format, "error", cerr)
					// Preserve raw YAML format so downstream Watch rejects it and retains old config.
					raw := ev.Data
					if int64(len(raw)) > defaultMaxBytes {
						raw = nil
					}
					conv = spi.ConfigEvent{Data: raw, Format: spi.FormatYAML, Version: ev.Version}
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
	if int64(len(ev.Data)) > defaultMaxBytes {
		return spi.ConfigEvent{}, fmt.Errorf("yaml: event exceeds max size %d", defaultMaxBytes)
	}
	switch ev.Format {
	case spi.FormatJSON:
		return ev, nil
	case spi.FormatYAML:
		data, err := decodeToJSON(ev.Data, defaultMaxBytes)
		if err != nil {
			return spi.ConfigEvent{}, err
		}
		return spi.ConfigEvent{Data: data, Format: spi.FormatJSON, Version: ev.Version}, nil
	default:
		return spi.ConfigEvent{}, fmt.Errorf("yaml: unsupported config format %d", ev.Format)
	}
}
