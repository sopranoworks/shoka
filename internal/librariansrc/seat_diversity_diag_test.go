package librariansrc_test

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// seatScript is a client that issues one search and then answers. It exists so the seats
// under test are retrieval's, not a model's: the shipped loop is driven, but the only
// tool call is the search whose auto-reads are the measurement.
type seatScript struct {
	query string

	mu    sync.Mutex
	calls int
}

func (s *seatScript) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls == 1 {
		in, err := json.Marshal(map[string]any{"query": s.query, "limit": 30})
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: "seat-search", Name: "search", Input: in,
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
		Type: llm.BlockText, Text: "The seats above are the measurement.",
	}}}, nil
}
