package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// LatestEventSeq returns the sequence of the newest stored event, or 0 when
// the ledger is empty.
func (s *Store) LatestEventSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events").Scan(&seq); err != nil {
		return 0, fmt.Errorf("read latest event sequence: %w", err)
	}
	return seq, nil
}

// EventsAfter returns up to limit events stored after afterSeq, across all
// runs, in commit order.
func (s *Store) EventsAfter(ctx context.Context, afterSeq int64, limit int) ([]domain.Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT seq, id, task_run_id, type, source, data, created_at
		FROM events WHERE seq > ? ORDER BY seq LIMIT ?`, afterSeq, limit)
	if err != nil {
		return nil, fmt.Errorf("query events after %d: %w", afterSeq, err)
	}
	defer rows.Close()

	var events []domain.Event
	for rows.Next() {
		var event domain.Event
		var createdAt int64
		if err := rows.Scan(&event.Seq, &event.ID, &event.TaskRunID, &event.Type, &event.Source, &event.Data, &createdAt); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		event.CreatedAt = time.Unix(0, createdAt).UTC()
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events after %d: %w", afterSeq, err)
	}
	return events, nil
}

// EventsChanged returns a channel that is closed when the next event is
// committed. Take the channel before reading, so an event committed between
// the read and the wait is never missed.
func (s *Store) EventsChanged() <-chan struct{} {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	if s.eventsChanged == nil {
		s.eventsChanged = make(chan struct{})
	}
	return s.eventsChanged
}

// signalEvents wakes every waiter of EventsChanged after a commit.
func (s *Store) signalEvents() {
	s.eventsMu.Lock()
	defer s.eventsMu.Unlock()
	if s.eventsChanged != nil {
		close(s.eventsChanged)
		s.eventsChanged = nil
	}
}
