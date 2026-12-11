package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// EventFeed is the slice of the ledger the event stream needs.
type EventFeed interface {
	LatestEventSeq(ctx context.Context) (int64, error)
	EventsAfter(ctx context.Context, afterSeq int64, limit int) ([]domain.Event, error)
	EventsChanged() <-chan struct{}
}

const (
	eventStreamBatch     = 100
	eventStreamHeartbeat = 15 * time.Second
)

// SetEventFeed enables the GET /v1/events/stream endpoint.
func (s *Server) SetEventFeed(feed EventFeed) {
	s.events = feed
}

// handleEventStream streams ledger events as Server-Sent Events. Each event's
// SSE id is its sequence, so a client that reconnects with Last-Event-ID gets
// every event it missed before the live ones.
func (s *Server) handleEventStream(w http.ResponseWriter, r *http.Request) {
	if s.events == nil {
		writeMessage(w, http.StatusServiceUnavailable, "event stream is not enabled")
		return
	}
	ctx := r.Context()

	var cursor int64
	if lastID := r.Header.Get("Last-Event-ID"); lastID != "" {
		seq, err := strconv.ParseInt(lastID, 10, 64)
		if err != nil || seq < 0 {
			writeMessage(w, http.StatusBadRequest, "Last-Event-ID must be an event sequence number")
			return
		}
		cursor = seq
	} else {
		seq, err := s.events.LatestEventSeq(ctx)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		cursor = seq
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	// Firefox fires EventSource's open event only once body data arrives
	// (https://bugzilla.mozilla.org/show_bug.cgi?id=780396), so the stream
	// starts with a comment instead of waiting for the first event.
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return
	}

	heartbeat := time.NewTicker(eventStreamHeartbeat)
	defer heartbeat.Stop()
	for {
		changed := s.events.EventsChanged()
		for {
			events, err := s.events.EventsAfter(ctx, cursor, eventStreamBatch)
			if err != nil {
				// The client reconnects with its Last-Event-ID and loses nothing.
				log.Printf("event stream: %v", err)
				return
			}
			for _, event := range events {
				if err := writeStreamEvent(w, event); err != nil {
					return
				}
				cursor = event.Seq
			}
			if len(events) < eventStreamBatch {
				break
			}
		}
		if err := controller.Flush(); err != nil {
			return
		}

		select {
		case <-changed:
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			if err := controller.Flush(); err != nil {
				return
			}
		case <-ctx.Done():
			return
		case <-s.done:
			return
		}
	}
}

func writeStreamEvent(w http.ResponseWriter, event domain.Event) error {
	data, err := json.Marshal(eventResponse{
		ID:        event.ID,
		TaskRunID: event.TaskRunID,
		Type:      event.Type,
		Source:    event.Source,
		Data:      event.Data,
		CreatedAt: event.CreatedAt,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Seq, data)
	return err
}
