// Package prompts holds Lassie's internal prompt texts as embeddable files:
// the built-in coordinator persona, the coordinator's control protocol, and
// the outcome protocol step agents receive. They are product surface, not
// code — edit the files, not Go strings. The texts ship inside the binary
// through go:embed.
package prompts

import (
	"embed"
	"strings"
)

//go:embed *.md
var files embed.FS

// CoordinatorPersona is the built-in engineering-manager persona, used by
// every project that does not reference a coordinator in the registry.
func CoordinatorPersona() string { return mustRead("coordinator-persona.md") }

// ChatProtocol teaches a Web UI chat harness how to inspect and submit Lassie
// work from its shell. It is code-owned and always appended to every chat.
func ChatProtocol() string { return mustRead("chat-protocol.md") }

// CoordinatorProtocol teaches a coordinator session how to drive Lassie, with
// the run id already substituted so no shell environment is trusted. It is the
// protocol layer of the briefing: code-owned, never overridable.
func CoordinatorProtocol(runID string) string {
	protocol := mustRead("coordinator-protocol.md")
	return strings.ReplaceAll(protocol, "{{RUN_ID}}", runID)
}

func mustRead(name string) string {
	content, err := files.ReadFile(name)
	if err != nil {
		panic("embedded prompt missing: " + name + ": " + err.Error())
	}
	return string(content)
}
