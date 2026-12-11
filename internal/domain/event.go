package domain

import (
	"encoding/json"
	"time"
)

type Event struct {
	// Seq is the event's position in the ledger's commit order, assigned
	// when the event is stored and never reused.
	Seq       int64
	ID        string
	TaskRunID string
	Type      string
	Data      json.RawMessage
	CreatedAt time.Time
}
