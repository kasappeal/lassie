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
	if !strings.Contains(persona, "workflows coordinator") {
		t.Errorf("persona = %.80q, want the manager persona text", persona)
	}

	protocol := CoordinatorProtocol("run-1")
	for _, fragment := range []string{"## Protocol", "select-workflow", "--title", "report-step", `shell:`, "settled", "parallel group", "start every step of the", "--step <step> [--step <step>...]", "add-artifact"} {
		if !strings.Contains(protocol, fragment) {
			t.Errorf("protocol missing %q", fragment)
		}
	}
	if !strings.Contains(protocol, "lassie coordinator select-workflow --run run-1") {
		t.Errorf("protocol must carry the concrete command with the run id, got %.120q", protocol)
	}
	if !strings.Contains(protocol, "lassie run --project") {
		t.Errorf("protocol must tell the coordinator how to submit new work, got %.120q", protocol)
	}
	normalized := strings.Join(strings.Fields(protocol), " ")
	for _, wrong := range []string{"sandbox is torn down", "no shell command works"} {
		if strings.Contains(normalized, wrong) {
			t.Errorf("protocol must not claim %q", wrong)
		}
	}
	if strings.Contains(protocol, "{{") {
		t.Errorf("protocol placeholders must be substituted, got %.120q", protocol)
	}
}

func TestChatProtocol(t *testing.T) {
	chat := ChatProtocol()
	if chat == "" {
		t.Fatal("ChatProtocol() is empty")
	}
	for _, fragment := range []string{"lassie run", "$LASSIE_BIN", "explicitly said yes"} {
		if !strings.Contains(chat, fragment) {
			t.Errorf("chat protocol missing %q", fragment)
		}
	}
	if strings.Contains(chat, "{{") {
		t.Errorf("chat protocol has unexpanded placeholder: %.120q", chat)
	}
}
