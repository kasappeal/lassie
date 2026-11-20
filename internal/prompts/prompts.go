// Package prompts holds Collie's internal prompt texts as embeddable files:
// the built-in coordinator persona, the coordinator's control protocol, and
// the outcome protocol step agents receive. They are product surface, not
// code — edit the files, not Go strings. The texts ship inside the binary
// through go:embed.
package prompts

import "embed"

//go:embed *.md
var files embed.FS

// CoordinatorPersona is the built-in engineering-manager persona, used by
// every project that does not reference a coordinator in the registry.
func CoordinatorPersona() string { return mustRead("coordinator-persona.md") }

// CoordinatorProtocol teaches a coordinator session how to drive Collie. It
// is the protocol layer of the briefing: code-owned, never overridable.
func CoordinatorProtocol() string { return mustRead("coordinator-protocol.md") }

// ResultProtocol is the outcome contract appended to direct step prompts:
// how an agent declares what concluded.
func ResultProtocol() string { return mustRead("result-protocol.md") }

func mustRead(name string) string {
	content, err := files.ReadFile(name)
	if err != nil {
		panic("embedded prompt missing: " + name + ": " + err.Error())
	}
	return string(content)
}
