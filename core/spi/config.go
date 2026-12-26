// Package spi defines pure stdlib port interfaces for infrastructure adapters.
package spi

import "context"

// ConfigFormat identifies the encoding of a configuration payload.
type ConfigFormat uint8

const (
	FormatUnknown ConfigFormat = iota
	FormatJSON
	FormatYAML
	FormatTOML
)

// ConfigEvent carries a full snapshot emitted by a ConfigSource.
type ConfigEvent struct {
	Data    []byte
	Format  ConfigFormat
	Version string
}

// ConfigSource abstracts static and dynamic configuration sources.
// Static sources return (nil, nil) from Watch.
type ConfigSource interface {
	Name() string
	Load(ctx context.Context) (ConfigEvent, error)
	Watch(ctx context.Context) (<-chan ConfigEvent, error)
}
