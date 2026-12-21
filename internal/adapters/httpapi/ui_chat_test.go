package httpapi_test

import "testing"

func TestChatClosesOnCleanSessionEnd(t *testing.T) {
	dir, _ := copyUIModules(t)
	script := chatHarnessPreamble + `
const chat = await import("./chat.js");
window.location.hash = "#/chat/proj";
const chatStatus = document.getElementById("chat-status");
const attachStatus = document.getElementById("attach-status");
const resetStatus = (el) => { el.hidden = true; el.textContent = ""; };
const openChat = () => {
  resetStatus(chatStatus);
  chat.openChatTerminal("proj");
  return webSocketInstances[webSocketInstances.length - 1];
};

// Clean close after open returns to the board and disposes the terminal.
let ws = openChat();
let terminal = terminalInstances[terminalInstances.length - 1];
ws.onopen();
ws.onclose({ code: 1000, reason: "session ended" });
assert.equal(window.location.hash, "#/");
assert.equal(terminal.disposed, true);

// Close before open keeps the page and shows the fallback banner.
window.location.hash = "#/chat/proj";
ws = openChat();
ws.onclose({ code: 1000 });
assert.equal(window.location.hash, "#/chat/proj");
assert.equal(chatStatus.hidden, false);
assert.equal(chatStatus.textContent, "Could not open the terminal.");
chat.closeChatTerminal();

// 1008 after open keeps the page with the reason.
window.location.hash = "#/chat/proj";
ws = openChat();
ws.onopen();
ws.onclose({ code: 1008, reason: "unknown project" });
assert.equal(window.location.hash, "#/chat/proj");
assert.equal(chatStatus.hidden, false);
assert.equal(chatStatus.textContent, "unknown project");
chat.closeChatTerminal();

// Abnormal close after open keeps the page with the fallback banner.
window.location.hash = "#/chat/proj";
ws = openChat();
ws.onopen();
ws.onclose({ code: 1006 });
assert.equal(window.location.hash, "#/chat/proj");
assert.equal(chatStatus.hidden, false);
assert.equal(chatStatus.textContent, "The session ended.");
chat.closeChatTerminal();

// Attach modal keeps the page on a clean close.
window.location.hash = "#/chat/proj";
resetStatus(attachStatus);
chat.openAttachModal("run-1", "");
ws = webSocketInstances[webSocketInstances.length - 1];
ws.onopen();
ws.onclose({ code: 1000, reason: "session ended" });
assert.equal(window.location.hash, "#/chat/proj");
assert.equal(attachStatus.hidden, false);
assert.equal(attachStatus.textContent, "session ended");
chat.closeAttachModal();

// A late close after the client closes the chat does not navigate.
window.location.hash = "#/chat/proj";
ws = openChat();
ws.onopen();
chat.closeChatTerminal();
ws.onclose({ code: 1000, reason: "session ended" });
assert.equal(window.location.hash, "#/chat/proj");
process.exit(0);
`
	runNodeScript(t, dir, "chat_session_end.mjs", script)
}
