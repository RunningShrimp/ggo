// Package watermillbroker bridges caller-owned Watermill publishers and
// subscribers to gGo, using CloudEvents binary-mode message metadata.
package watermillbroker

import (
	"bytes"
	"cmp"
	"errors"
	"maps"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/ThreeDotsLabs/watermill/message"
)

const (
	CESpecVersion = "ce-specversion"
	CEID          = "ce-id"
	CESource      = "ce-source"
	CEType        = "ce-type"
	CESubject     = "ce-subject"
	CETime        = "ce-time"
	CEDataSchema  = "ce-dataschema"
	CETraceParent = "traceparent"
	CEIdempotency = "ce-idempotencykey"
	contentType   = "content-type"
	messageKey    = "x-ggo-key"
)

// ToWatermillMessage copies the envelope. Explicit attributes take precedence over headers.
func ToWatermillMessage(msg spi.Message, defaultSource string) (*message.Message, error) {
	id := cmp.Or(msg.ID, msg.Headers[CEID])
	source := cmp.Or(msg.Source, msg.Headers[CESource], defaultSource)
	typ := cmp.Or(msg.Type, msg.Headers[CEType], msg.Topic)
	if id == "" || source == "" || typ == "" {
		return nil, errors.New("watermill: missing CloudEvents id, source or type")
	}
	wm := message.NewMessage(id, bytes.Clone(msg.Payload))
	maps.Copy(wm.Metadata, msg.Headers)
	h := wm.Metadata
	h[CESpecVersion], h[CEID], h[CESource], h[CEType] = "1.0", id, source, typ
	for k, v := range map[string]string{CESubject: msg.Subject, contentType: msg.ContentType, CETraceParent: msg.TraceParent, CEIdempotency: msg.IdempotencyKey, messageKey: msg.Key} {
		if v != "" {
			h[k] = v
		}
	}
	if !msg.Time.IsZero() {
		h[CETime] = msg.Time.Format(time.RFC3339Nano)
	}
	return wm, nil
}

// FromWatermillMessage preserves extension headers and accepts non-CloudEvents messages.
func FromWatermillMessage(topic string, wm *message.Message) spi.Message {
	if wm == nil {
		return spi.Message{}
	}
	h := wm.Metadata
	when, _ := time.Parse(time.RFC3339Nano, h[CETime])
	return spi.Message{
		Topic: topic, Key: h[messageKey], Payload: bytes.Clone(wm.Payload), Headers: maps.Clone(h),
		ID: cmp.Or(h[CEID], wm.UUID), Source: h[CESource], Type: h[CEType], Subject: h[CESubject], Time: when,
		ContentType: h[contentType], TraceParent: h[CETraceParent], IdempotencyKey: h[CEIdempotency],
	}
}
