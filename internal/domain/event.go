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
	// Source is the source of the event's run, copied when the event is
	// stored so it outlives the run (run_deleted) and survives replays.
	Source    string
	Data      json.RawMessage
	CreatedAt time.Time
}
