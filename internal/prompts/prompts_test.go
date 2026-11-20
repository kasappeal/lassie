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

	protocol := CoordinatorProtocol()
	for _, fragment := range []string{"## Protocol", "select-workflow", "report-step"} {
		if !strings.Contains(protocol, fragment) {
			t.Errorf("protocol missing %q", fragment)
		}
	}

	result := ResultProtocol()
	for _, fragment := range []string{"COLLIE-RESULT: succeeded", "COLLIE-RESULT: failed"} {
		if !strings.Contains(result, fragment) {
			t.Errorf("result protocol missing %q", fragment)
		}
	}
}
