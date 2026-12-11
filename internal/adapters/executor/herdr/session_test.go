package herdr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFinalMessage(t *testing.T) {
	t.Run("returns the last assistant text of a pi transcript", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "session.jsonl")
		transcript := `{"type":"session","version":3,"id":"s"}
{"type":"message","message":{"role":"system","content":""}}
{"type":"message","message":{"role":"user","content":[{"type":"text","text":"prove it"}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"thinking","thinking":"plan"},{"type":"text","text":"Starting."},{"type":"toolCall","name":"bash"}]}}
{"type":"message","message":{"role":"toolResult","content":[{"type":"text","text":"ok"}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"First line.\nSecond line."}]}}
{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","name":"bash"}]}}
`
		if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}

		message, err := finalMessage(AgentSession{Agent: "pi", Kind: "path", Value: path})
		if err != nil {
			t.Fatalf("finalMessage() unexpected error: %v", err)
		}
		if want := "First line.\nSecond line."; message != want {
			t.Errorf("message = %q, want %q", message, want)
		}
	})

	t.Run("accepts a string content and skips a partial trailing line", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "session.jsonl")
		transcript := `{"type":"message","message":{"role":"assistant","content":"plain text"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"the plan`
		if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
			t.Fatalf("write transcript: %v", err)
		}

		message, err := finalMessage(AgentSession{Agent: "pi", Kind: "path", Value: path})
		if err != nil {
			t.Fatalf("finalMessage() unexpected error: %v", err)
		}
		if want := "plain text"; message != want {
			t.Errorf("message = %q, want %q", message, want)
		}
	})

	t.Run("ignores sessions it does not know how to read", func(t *testing.T) {
		for _, session := range []AgentSession{
			{Agent: "claude", Kind: "path", Value: "/tmp/session.jsonl"},
			{Agent: "pi", Kind: "id", Value: "session-id"},
			{Agent: "pi", Kind: "path", Value: ""},
		} {
			message, err := finalMessage(session)
			if err != nil || message != "" {
				t.Errorf("finalMessage(%+v) = %q, %v, want empty and no error", session, message, err)
			}
		}
	})

	t.Run("reports a transcript that cannot be opened", func(t *testing.T) {
		if _, err := finalMessage(AgentSession{Agent: "pi", Kind: "path", Value: filepath.Join(t.TempDir(), "missing.jsonl")}); err == nil {
			t.Fatal("finalMessage() error = nil, want the open error")
		}
	})
}
