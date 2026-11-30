// Package journal retains the E2B journal import path for adapter callers.
package journal

import "github.com/dac-plane/dac-plane/adapterkit/environmentjournal"

type Store = journal.Store
type Operation = journal.Operation

var ErrPayloadMismatch = journal.ErrPayloadMismatch

func Open(path string) (*Store, error) { return journal.Open(path) }
