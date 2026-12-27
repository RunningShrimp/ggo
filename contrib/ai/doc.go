// Package aiobs records vendor-neutral model usage and streams decoded
// provider events to an SSE response. The caller owns authentication, wire
// decoding, the producer goroutine and the telemetry providers.
package aiobs
