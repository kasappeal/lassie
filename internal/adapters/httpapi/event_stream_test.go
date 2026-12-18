package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestEventStreamReplaysAfterLastEventIDThenStreamsLive(t *testing.T) {
	feed := newFakeEventFeed(streamEvent(1), streamEvent(2), streamEvent(3))
	server := newStreamServer(t, feed)

	stream := openStream(t, server.URL, "1")
	if got := stream.next(t); got.id != "2" || got.event.ID != "event-2" {
		t.Fatalf("first replayed = %+v, want id 2 event-2", got)
	}
	if got := stream.next(t); got.id != "3" || got.event.ID != "event-3" {
		t.Fatalf("second replayed = %+v, want id 3 event-3", got)
	}

	feed.append(streamEvent(4))
	got := stream.next(t)
	if got.id != "4" || got.event.ID != "event-4" {
		t.Fatalf("live = %+v, want id 4 event-4", got)
	}
	if got.event.TaskRunID != "run-1" || got.event.Type != "run_updated" || string(got.event.Data) != `{"n":4}` {
		t.Errorf("live payload = %+v, want run-1 run_updated {\"n\":4}", got.event)
	}
}

func TestEventStreamCarriesRunSource(t *testing.T) {
	withSource := streamEvent(1)
	withSource.Type = "run_deleted"
	withSource.Source = "github-personal:kasappeal/lassie#12"
	feed := newFakeEventFeed(withSource, streamEvent(2))
	server := newStreamServer(t, feed)

	stream := openStream(t, server.URL, "0")
	if got := stream.next(t); got.event.Source != withSource.Source {
		t.Errorf("source = %q, want %q", got.event.Source, withSource.Source)
	}
	if got := stream.next(t); strings.Contains(got.raw, `"source"`) {
		t.Errorf("event without source = %s, want no source field", got.raw)
	}
}

func TestEventStreamWithoutLastEventIDStartsAtNewestEvent(t *testing.T) {
	feed := newFakeEventFeed(streamEvent(1), streamEvent(2))
	server := newStreamServer(t, feed)

	stream := openStream(t, server.URL, "")
	feed.append(streamEvent(3))
	if got := stream.next(t); got.id != "3" {
		t.Fatalf("first streamed id = %q, want 3 (older events are not replayed)", got.id)
	}
}

func TestEventStreamSendsDataBeforeTheFirstEvent(t *testing.T) {
	// Firefox opens an EventSource only once body data arrives.
	server := newStreamServer(t, newFakeEventFeed(streamEvent(1)))

	stream := openStream(t, server.URL, "")
	line := make(chan string, 1)
	go func() {
		if stream.reader.Scan() {
			line <- stream.reader.Text()
		}
	}()
	select {
	case got := <-line:
		if got != ": connected" {
			t.Fatalf("first line = %q, want the \": connected\" comment", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no body data before the first event")
	}
}

func TestEventStreamRejectsInvalidLastEventID(t *testing.T) {
	server := newStreamServer(t, newFakeEventFeed())

	request, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/events/stream", nil)
	request.Header.Set("Last-Event-ID", "event-1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.StatusCode)
	}
}

func TestEventStreamUnavailableWithoutFeed(t *testing.T) {
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	api.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/events/stream", nil))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

func TestEventStreamEndsOnShutdown(t *testing.T) {
	feed := newFakeEventFeed()
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	api.SetEventFeed(feed)
	server := httptest.NewServer(api.Handler())
	defer server.Close()

	stream := openStream(t, server.URL, "")
	if err := api.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		for stream.reader.Scan() {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream still open after Shutdown")
	}
}

type fakeEventFeed struct {
	mu      sync.Mutex
	events  []domain.Event
	changed chan struct{}
}

func newFakeEventFeed(events ...domain.Event) *fakeEventFeed {
	return &fakeEventFeed{events: events, changed: make(chan struct{})}
}

func (f *fakeEventFeed) append(event domain.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *fakeEventFeed) LatestEventSeq(ctx context.Context) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.events) == 0 {
		return 0, nil
	}
	return f.events[len(f.events)-1].Seq, nil
}

func (f *fakeEventFeed) EventsAfter(ctx context.Context, afterSeq int64, limit int) ([]domain.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var events []domain.Event
	for _, event := range f.events {
		if event.Seq > afterSeq && len(events) < limit {
			events = append(events, event)
		}
	}
	return events, nil
}

func (f *fakeEventFeed) EventsChanged() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.changed
}

func streamEvent(seq int64) domain.Event {
	return domain.Event{
		Seq:       seq,
		ID:        "event-" + string(rune('0'+seq)),
		TaskRunID: "run-1",
		Type:      "run_updated",
		Data:      json.RawMessage(`{"n":` + string(rune('0'+seq)) + `}`),
		CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
	}
}

func newStreamServer(t *testing.T, feed *fakeEventFeed) *httptest.Server {
	t.Helper()
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	api.SetEventFeed(feed)
	server := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		_ = api.Shutdown(context.Background())
		server.Close()
	})
	return server
}

type sseStream struct {
	reader *bufio.Scanner
}

type sseMessage struct {
	id    string
	raw   string
	event struct {
		ID        string          `json:"id"`
		TaskRunID string          `json:"task_run_id"`
		Type      string          `json:"type"`
		Source    string          `json:"source"`
		Data      json.RawMessage `json:"data"`
	}
}

// openStream connects and returns once the response headers arrived, so the
// server has taken its starting cursor.
func openStream(t *testing.T, baseURL, lastEventID string) *sseStream {
	t.Helper()
	request, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/events/stream", nil)
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	t.Cleanup(func() { response.Body.Close() })
	if response.StatusCode != http.StatusOK {
		t.Fatalf("stream status = %d, want 200", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	return &sseStream{reader: bufio.NewScanner(response.Body)}
}

// next reads one SSE message, skipping comments, with a timeout.
func (s *sseStream) next(t *testing.T) sseMessage {
	t.Helper()
	result := make(chan sseMessage, 1)
	go func() {
		var message sseMessage
		for s.reader.Scan() {
			line := s.reader.Text()
			switch {
			case line == "" && message.id != "":
				result <- message
				return
			case strings.HasPrefix(line, "id: "):
				message.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				message.raw = strings.TrimPrefix(line, "data: ")
				_ = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &message.event)
			}
		}
		close(result)
	}()
	select {
	case message, ok := <-result:
		if !ok {
			t.Fatal("stream ended before the next message")
		}
		return message
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the next stream message")
	}
	return sseMessage{}
}
