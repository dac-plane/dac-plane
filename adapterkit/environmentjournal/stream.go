package journal

import (
	"context"
	"io"
	"time"

	"github.com/dac-plane/dac-plane/adapterkit"
	"github.com/dac-plane/dac-plane/adapterkit/wire"
)

type observationStream struct {
	store     *Store
	operation string
	after     uint64
	connected bool
	closed    bool
}

func (s *observationStream) Next(ctx context.Context) (wire.StreamFrame, error) {
	if s.closed {
		return wire.StreamFrame{}, io.EOF
	}
	if s.connected {
		s.connected = false
		return wire.StreamFrame{Kind: wire.StreamConnected, ServerTime: time.Now().UTC()}, nil
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		entries, err := s.store.EventsAfter(s.operation, s.after)
		if err != nil {
			return wire.StreamFrame{}, err
		}
		if len(entries) > 0 {
			s.after = entries[len(entries)-1].UpdatedSequence
			return wire.StreamFrame{Kind: wire.StreamRows, ServerTime: time.Now().UTC(), Rows: &wire.Rows{Entries: entries}}, nil
		}
		select {
		case <-ctx.Done():
			return wire.StreamFrame{}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *observationStream) Close() error { s.closed = true; return nil }

// Subscribe returns the durable observations for one operation.
func (s *Store) Subscribe(cursor wire.Cursor) adapterkit.Stream {
	return &observationStream{store: s, operation: cursor.Operation, after: cursor.After, connected: true}
}
