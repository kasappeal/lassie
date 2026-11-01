package domain

import (
	"encoding/json"
	"time"
)

type Event struct {
	ID        string
	TaskRunID string
	Type      string
	Data      json.RawMessage
	CreatedAt time.Time
}
