package prompts

import (
	"strings"
	"testing"
)

// The accessor functions panic when an embedded file is missing, which
// would otherwise surface only at the first real briefing. This test keeps
// that failure at build time.
func TestEmbeddedPrompts(t *testing.T) {
	persona := CoordinatorPersona()
	if !strings.Contains(persona, "engineering coordinator") {
		t.Errorf("persona = %.80q, want the manager persona text", persona)
	}

	protocol := CoordinatorProtocol("/usr/local/bin/collie", "run-1")
	for _, fragment := range []string{"## Protocol", "select-workflow", "--title", "report-step", `shell:`} {
		if !strings.Contains(protocol, fragment) {
			t.Errorf("protocol missing %q", fragment)
		}
	}
	if !strings.Contains(protocol, "/usr/local/bin/collie coordinator select-workflow --run run-1") {
		t.Errorf("protocol must carry the concrete command with the run id, got %.120q", protocol)
	}
	if strings.Contains(protocol, "{{BINARY}}") {
		t.Errorf("protocol placeholders must be substituted, got %.120q", protocol)
	}

}
