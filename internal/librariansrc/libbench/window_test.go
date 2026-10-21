package libbench

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// windowClient is a client that states a window and answers every request with a final text,
// counting how many times it was asked for the window.
type windowClient struct {
	asked  atomic.Int64
	tokens int
}

func (c *windowClient) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "an answer"}}}, nil
}

func (c *windowClient) ContextWindow(context.Context) (int, string, error) {
	c.asked.Add(1)
	return c.tokens, llm.WindowSourceAPI, nil
}

func askUnder(t *testing.T, cfg Config, c *windowClient) librarian.Trace {
	t.Helper()
	lib := librarian.New(c, 4)
	installWindow(context.Background(), lib, cfg)
	res, err := lib.Ask(context.Background(), librarian.Request{Question: "q", Root: t.TempDir()})
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	return res.Trace
}

func TestWindowSelectsFloorOrOwn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindowSelectsFloorOrOwn")()
	base := Config{Name: "a", Provider: "openai", BaseURL: "http://x/v1", Model: "m"}

	// The default is the floor: nothing is asked of the client and the budget is the floor's.
	c := &windowClient{tokens: 200000}
	floor := askUnder(t, base, c)
	if c.asked.Load() != 0 {
		t.Errorf("floor asked the client for its window %d times, want 0", c.asked.Load())
	}
	if floor.BudgetTokens == 200000 {
		t.Errorf("floor budgeted against the client's own window (%d)", floor.BudgetTokens)
	}
	explicit := base
	explicit.Window = WindowFloor
	if got := askUnder(t, explicit, &windowClient{tokens: 200000}); got.BudgetTokens != floor.BudgetTokens || got.BudgetSource != floor.BudgetSource {
		t.Errorf("window: floor gave %d/%s, the default gave %d/%s; they must be the same", got.BudgetTokens, got.BudgetSource, floor.BudgetTokens, floor.BudgetSource)
	}

	// Own, nothing declared: the product's derivation is asked, and its answer is the budget.
	own := base
	own.Window = WindowOwn
	c = &windowClient{tokens: 200000}
	got := askUnder(t, own, c)
	if c.asked.Load() != 1 || got.BudgetTokens != 200000 || got.BudgetSource != librarian.SourceAPI {
		t.Errorf("own: asked %d, budget %d/%s; want one derivation and 200000/%s", c.asked.Load(), got.BudgetTokens, got.BudgetSource, librarian.SourceAPI)
	}

	// Own with a declared window: the declared value wins and nothing is asked.
	own.ContextTokens = 32768
	c = &windowClient{tokens: 200000}
	got = askUnder(t, own, c)
	if c.asked.Load() != 0 || got.BudgetTokens != 32768 || got.BudgetSource != librarian.SourceConfigured {
		t.Errorf("own+declared: asked %d, budget %d/%s; want none asked and 32768/%s", c.asked.Load(), got.BudgetTokens, got.BudgetSource, librarian.SourceConfigured)
	}
}

func TestValidateWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestValidateWindow")()
	for _, tc := range []struct {
		c    Config
		want string // substring of the error, "" for none
	}{
		{Config{}, ""},
		{Config{Window: "floor"}, ""},
		{Config{Window: "own"}, ""},
		{Config{Window: "own", ContextTokens: 8192}, ""},
		{Config{Window: "floor", ContextTokens: 8192}, "would ignore it"},
		{Config{ContextTokens: 8192}, "would ignore it"},
		{Config{Window: "large"}, "neither"},
		{Config{Window: "own", ContextTokens: -1}, "negative"},
	} {
		err := tc.c.ValidateWindow()
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%+v: unexpected error %v", tc.c, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%+v: error %v, want one containing %q", tc.c, err, tc.want)
		}
	}
}

func TestLoadConfigsRefusesAWindowItDoesNotKnow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoadConfigsRefusesAWindowItDoesNotKnow")()
	path := filepath.Join(t.TempDir(), "arm.yaml")
	if err := os.WriteFile(path, []byte("configs:\n  - name: a\n    provider: openai\n    model: m\n    window: large\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfigs(path); err == nil || !strings.Contains(err.Error(), "neither") {
		t.Errorf("LoadConfigs accepted window: large (err %v)", err)
	}
	if err := os.WriteFile(path, []byte("configs:\n  - name: a\n    provider: openai\n    model: m\n    window: own\n    context_tokens: 65536\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cs, err := LoadConfigs(path)
	if err != nil || len(cs) != 1 || cs[0].WindowKind() != WindowOwn || cs[0].ContextTokens != 65536 {
		t.Errorf("LoadConfigs(own, 65536) = %+v, %v", cs, err)
	}
}
