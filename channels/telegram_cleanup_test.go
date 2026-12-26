package channels

import (
	"testing"

	"message-consolidator/types"

	"github.com/gotd/td/telegram"
)

func TestTelegramCleanupAfterLogout(t *testing.T) {
	m := NewTelegramManager()
	state := &tgAuthState{}
	client := &telegram.Client{}
	m.states["e"] = state
	m.clients["e"] = client
	m.chatBuf.buf["e"] = map[string][]types.RawMessage{"chat": {{Text: "old"}}}
	if err := m.LogoutTelegram("e"); err != nil {
		t.Fatal(err)
	}
	m.cleanupClient("e", client, state)
	if _, ok := m.clients["e"]; ok {
		t.Fatal("logged out client remains")
	}
	if _, ok := m.chatBuf.buf["e"]; ok {
		t.Fatal("logged out buffer remains")
	}
}

func TestTelegramCleanupPreservesNewGeneration(t *testing.T) {
	m := NewTelegramManager()
	oldState, newState := &tgAuthState{}, &tgAuthState{}
	oldClient, newClient := &telegram.Client{}, &telegram.Client{}
	m.states["e"] = newState
	m.clients["e"] = oldClient
	m.chatBuf.buf["e"] = map[string][]types.RawMessage{"chat": {{Text: "new"}}}
	m.cleanupClient("e", oldClient, oldState)
	if m.clients["e"] != oldClient || len(m.chatBuf.buf["e"]) == 0 {
		t.Fatal("new state lost its client or buffer during registration")
	}
	m.clients["e"] = newClient
	m.cleanupClient("e", oldClient, oldState)
	if m.clients["e"] != newClient {
		t.Fatal("new client removed")
	}
	if _, ok := m.chatBuf.buf["e"]; !ok {
		t.Fatal("new buffer removed")
	}
}
