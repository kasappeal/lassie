package herdr

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// transcriptLineMaxBytes bounds one JSONL entry. Sessions carry tool results
// inline (a read image alone can be a hundred kilobytes), so the scanner
// needs far more than bufio's default line size.
const transcriptLineMaxBytes = 4 << 20

// finalMessage reads the last text an agent wrote from its harness transcript.
// pi appends one JSON object per turn to the session file; the last assistant
// message that carried text is the message the agent settled on.
func finalMessage(session AgentSession) (string, error) {
	if session.Agent != "pi" || session.Kind != "path" || session.Value == "" {
		return "", nil
	}
	file, err := os.Open(session.Value)
	if err != nil {
		return "", fmt.Errorf("open pi session %q: %w", session.Value, err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), transcriptLineMaxBytes)
	message := ""
	for scanner.Scan() {
		var entry transcriptEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			// A session still being written can end mid-line: skip what does not parse.
			continue
		}
		if entry.Type != "message" || entry.Message.Role != "assistant" {
			continue
		}
		if text := entry.text(); text != "" {
			message = text
		}
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("read pi session %q: %w", session.Value, err)
	}
	return strings.TrimSpace(message), nil
}

// transcriptEntry is the slice of a pi session line this reader needs.
type transcriptEntry struct {
	Type    string `json:"type"`
	Message struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// text joins the text parts of the message content. Content is an array of
// typed parts in current sessions and a plain string in older ones.
func (e transcriptEntry) text() string {
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(e.Message.Content, &parts); err == nil {
		var texts []string
		for _, part := range parts {
			if part.Type == "text" && part.Text != "" {
				texts = append(texts, part.Text)
			}
		}
		return strings.Join(texts, "\n")
	}
	var plain string
	if err := json.Unmarshal(e.Message.Content, &plain); err == nil {
		return plain
	}
	return ""
}
