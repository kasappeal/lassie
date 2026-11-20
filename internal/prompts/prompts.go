// Package prompts holds Collie's internal prompt texts as embeddable files:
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

// CoordinatorProtocol teaches a coordinator session how to drive Collie, with
// the binary path and run id already substituted so no shell environment is
// trusted. It is the protocol layer of the briefing: code-owned, never
// overridable.
func CoordinatorProtocol(binaryPath, runID string) string {
	protocol := mustRead("coordinator-protocol.md")
	return strings.NewReplacer(
		"{{BINARY}}", binaryPath,
		"{{RUN_ID}}", runID,
	).Replace(protocol)
}

func mustRead(name string) string {
	content, err := files.ReadFile(name)
	if err != nil {
		panic("embedded prompt missing: " + name + ": " + err.Error())
	}
	return string(content)
}
