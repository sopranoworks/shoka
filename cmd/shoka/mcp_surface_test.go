package main

// The MCP surface, through a real session, for the tools that had none.
//
// # What was missing
//
// `94755aa` pinned five things about search_files at the MCP boundary and nothing
// about anything else. Of the 32 tools this server registers, most were tested only
// BELOW the boundary — the handler called as a Go function, with a Go struct for
// input — and a Go struct says nothing about what a client may send, what the
// server refuses, or what a refusal looks like on the wire. Two whole questions
// lived only in the registration site's source: whether a tool is registered at all,
// and at which authorization level.
//
// # No model, no backend, no credential
//
// Nothing here calls a model. Where a librarian must be configured for the tool to
// be registered, it is configured at an address nothing listens on
// (unroutableBackend), so a call that leaked past the boundary this file is testing
// would fail loudly on connect rather than quietly reaching the deployment's
// endpoint. Every assertion here is about registration, schema, argument validation
// and refusal — the four things a boundary decides before any backend is involved.

import (
	"context"
	"io"
	"log/slog"
	"sort"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/authz"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// unroutableBackend is a librarian base URL nothing listens on. It is not a
// deployment's endpoint and is not read from one: port 1 is reserved and refused
// immediately. Registration builds no client and makes no request (the tool is
// semantic search and needs no chat model), so the address is never dialled by
// registration; it is there so that a call which leaked past the boundary this file
// tests would fail loudly and locally instead of reaching a deployment's endpoint. A
// test that needs a live endpoint is a live gate and belongs behind livegate.
const unroutableBackend = "http://127.0.0.1:1"

// surfaceProject is the namespace/project every call below targets.
const (
	surfaceNS   = "ns"
	surfaceProj = "proj"
)

// librarianConfigured is a config whose librarian is switched ON. The model name is
// a placeholder, not a deployment's model: nothing here asks the model anything, and
// the string only has to be non-empty for the tool to register.
func librarianConfigured() *config.Config {
	cfg := &config.Config{}
	cfg.Librarian = config.LLMConfig{
		Provider: "anthropic",
		BaseURL:  unroutableBackend,
		Model:    "placeholder-not-a-deployment-model",
	}
	return cfg
}

// surfaceSession builds the REAL server — setupMCPServer, the same function main
// calls, with both receiving middlewares installed — and connects a client to it.
//
// scope is the authenticated principal's scope, carried on the context the SERVER
// session is connected with; that is the context AuthzMiddleware reads, so a scoped
// principal here is enforced for every call the client makes. The empty scope is the
// super-user (pkg/authz), which is what every production token carries today.
func surfaceSession(t *testing.T, cfg *config.Config, scope string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject(surfaceNS, surfaceProj))

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := setupMCPServer(ctx, cfg, s, logger, notify.NewCenter(100))

	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(auth.WithPrincipal(ctx, auth.Principal{Scope: scope}), st, nil)
	require.NoError(t, err)

	cs, err := mcp.NewClient(&mcp.Implementation{Name: "surface-test", Version: "0"}, nil).
		Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func listed(t *testing.T, cs *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	return res.Tools
}

func listedNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	var names []string
	for _, tl := range listed(t, cs) {
		names = append(names, tl.Name)
	}
	return names
}

// routingArgs is namespace/project_name, but only the ones this tool's schema
// declares. Not every tool takes both: the namespace-wide ones (rename_namespace,
// create_namespace) have no project, and their schemas refuse unknown properties, so
// sending a project_name to them is rejected as an unexpected argument rather than
// reaching the thing a test meant to reach.
func routingArgs(t *testing.T, schemas map[string]map[string]any, tool string) map[string]any {
	t.Helper()
	sc, ok := schemas[tool]
	require.True(t, ok, "%s is not in tools/list", tool)
	props, _ := sc["properties"].(map[string]any)
	args := map[string]any{}
	if _, ok := props["namespace"]; ok {
		args["namespace"] = surfaceNS
	}
	if _, ok := props["project_name"]; ok {
		args["project_name"] = surfaceProj
	}
	return args
}

// schemasOf indexes the input schema of every listed tool by name, as the client
// received it.
func schemasOf(t *testing.T, cs *mcp.ClientSession) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, tl := range listed(t, cs) {
		sc, ok := tl.InputSchema.(map[string]any)
		require.True(t, ok, "%s: input schema is %T, not a JSON object", tl.Name, tl.InputSchema)
		out[tl.Name] = sc
	}
	return out
}

// resultText is what the client received, as text. A tool error is an IsError
// result carrying content — not a transport error — so this is where a refusal and a
// validation failure both end up.
func resultText(res *mcp.CallToolResult) string {
	if res == nil {
		return "<nil result>"
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err, "tools/call %s must not fail at the transport", name)
	return res
}

// registeredTools is what this server exposes, and it is written out rather than
// derived so that a tool APPEARING is as red as a tool vanishing. A surface grows by
// someone adding a line at the registration site; whether that line was meant to
// ship is a question worth one failing test.
var registeredTools = []string{
	"append_to_file",
	"ask_the_librarian",
	"copy_file",
	"create_namespace",
	"create_project",
	"delete_file",
	"delete_namespace",
	"delete_project",
	"get_diff",
	"get_history",
	"get_server_info",
	"list_deleted",
	"list_files",
	"list_files_since",
	"list_projects",
	"move_file",
	"move_project",
	"namespace_health",
	"namespace_recover",
	"patch_file",
	"read_file",
	"read_file_at_version",
	"read_summary",
	"recover_project",
	"rename_namespace",
	"rename_project",
	"restore_file_at_version",
	"revive_file",
	"search_files",
	"subscribe",
	"unsubscribe",
	"write_file",
}

// TestMCPSurface_TheRegisteredSetIsExactlyThis walks tools/list on the real server.
func TestMCPSurface_TheRegisteredSetIsExactlyThis(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_TheRegisteredSetIsExactlyThis")()
	got := listedNames(t, surfaceSession(t, librarianConfigured(), ""))
	sorted := append([]string(nil), got...)
	sort.Strings(sorted)
	assert.Equal(t, registeredTools, sorted,
		"the set of tools this server exposes changed. If that was intended, change this list "+
			"in the same commit — and check the tool is classified in internal/tools/authz.go, "+
			"because an unclassified tool is reachable only by a super-user and says nothing "+
			"about why")

	// ask_the_librarian is the one conditional registration, so the unconditional set
	// is this minus one. Asserting the difference by NAME rather than by count keeps a
	// second tool quietly disappearing from being masked by the librarian's absence.
	off := listedNames(t, surfaceSession(t, &config.Config{}, ""))
	sort.Strings(off)
	var wantOff []string
	for _, n := range registeredTools {
		if n != "ask_the_librarian" {
			wantOff = append(wantOff, n)
		}
	}
	assert.Equal(t, wantOff, off,
		"with no librarian configured the surface must be the same set minus ask_the_librarian")
}

// TestMCPSurface_NoToolDeclaresAnOutputSchemaOrSendsStructuredContent pins that every tool is
// text only: tools/list carries no outputSchema for any of them, and a result carries no
// structuredContent (docs/contracts/mcp-v1.md, "Result forms").
func TestMCPSurface_NoToolDeclaresAnOutputSchemaOrSendsStructuredContent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_NoToolDeclaresAnOutputSchemaOrSendsStructuredContent")()
	cs := surfaceSession(t, librarianConfigured(), "")
	for _, tl := range listed(t, cs) {
		assert.Nil(t, tl.OutputSchema, "%s declares an outputSchema; every tool returns text only", tl.Name)
	}
	for _, name := range []string{"get_server_info", "list_projects"} {
		res := call(t, cs, name, map[string]any{})
		assert.False(t, res.IsError, "%s: %s", name, resultText(res))
		assert.Nil(t, res.StructuredContent, "%s sent structuredContent", name)
		require.Len(t, res.Content, 1, "%s: one text block", name)
		_, isText := res.Content[0].(*mcp.TextContent)
		assert.True(t, isText, "%s: content is %T, want text", name, res.Content[0])
	}
	res := call(t, cs, "list_projects", map[string]any{})
	assert.Equal(t, surfaceNS+"/"+surfaceProj, strings.TrimSpace(resultText(res)),
		"list_projects is one ns/proj per line")
}

// TestMCPSurface_TheCoreToolsComeFirstOnTheRealServer pins the core-first ordering
// against the tools this server actually registers. internal/tools' own ordering
// test uses stub tools of the same names, which proves the middleware reorders but
// not that the middleware is installed HERE, on the real catalogue.
func TestMCPSurface_TheCoreToolsComeFirstOnTheRealServer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_TheCoreToolsComeFirstOnTheRealServer")()
	got := listedNames(t, surfaceSession(t, librarianConfigured(), ""))
	require.GreaterOrEqual(t, len(got), 8)
	assert.Equal(t,
		[]string{"read_file", "write_file", "list_files", "read_summary",
			"search_files", "get_history", "patch_file", "append_to_file"},
		got[:8],
		"the eight core tools must lead tools/list, in this order (internal/tools/ordering.go, "+
			"coreToolOrder). This asserts the middleware is installed on the REAL server, which "+
			"a test over stub tools cannot")
}

// TestMCPSurface_EveryRegisteredToolIsClassifiedAndNothingElseIs holds the two sets
// against each other in both directions.
//
// A tool that is registered but unclassified is not insecure — it fails CLOSED to
// admin — but it is undiagnosable: a read-scoped caller is refused and nothing in
// the tree says whether that was a decision or an omission. A name that is
// classified but registered nowhere is the same drift pointing the other way, and it
// is how a retired tool's level outlives it.
func TestMCPSurface_EveryRegisteredToolIsClassifiedAndNothingElseIs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_EveryRegisteredToolIsClassifiedAndNothingElseIs")()
	declared := tools.DeclaredLevels()
	for _, name := range listedNames(t, surfaceSession(t, librarianConfigured(), "")) {
		lvl, ok := declared[name]
		assert.True(t, ok,
			"%s is registered but absent from internal/tools/authz.go's toolLevels. It is not "+
				"reachable by a non-super-user (unclassified fails closed to admin) and nothing "+
				"records whether that is what was meant", name)
		if ok {
			assert.Contains(t, []authz.Level{authz.LevelRead, authz.LevelWrite, authz.LevelAdmin}, lvl,
				"%s is classified at %v, which is not one of the three levels", name, lvl)
		}
	}

	registered := map[string]bool{}
	for _, n := range registeredTools {
		registered[n] = true
	}
	for name := range declared {
		assert.True(t, registered[name],
			"%s carries an authorization level but no tool of that name is registered. Either "+
				"the registration was dropped and the level outlived it, or the name is a typo "+
				"that has been silently classifying nothing", name)
	}
}

// gatedArgs supplies, for every tool classified ABOVE read, the arguments its schema
// requires beyond namespace/project_name. The map is keyed by tool name and the tests
// below walk the CLASSIFICATION rather than this map, so a tool raised to write or
// admin without a line here fails rather than going quietly untested.
//
// Nothing here is ever executed: each call below is stopped either by authorization or
// by schema validation, both of which happen before a handler runs.
var gatedArgs = map[string]map[string]any{
	// write
	"write_file":              {"path": "a.md", "content": "x"},
	"patch_file":              {"path": "a.md", "old_string": "x", "new_string": "y"},
	"append_to_file":          {"path": "a.md", "content": "x"},
	"delete_file":             {"path": "a.md"},
	"move_file":               {"source_path": "a.md", "target_path": "b.md"},
	"copy_file":               {"source_namespace": surfaceNS, "source_project_name": surfaceProj, "source_path": "a.md", "path": "b.md"},
	"restore_file_at_version": {"path": "a.md", "commit_hash": "deadbeef"},
	// admin
	"revive_file":       {"path": "a.md"},
	"rename_project":    {"new_project_name": "other"},
	"move_project":      {"new_namespace": "other"},
	"rename_namespace":  {"new_namespace": "other"},
	"namespace_recover": {"action": "drop_missing"},
	// admin, and taking nothing beyond the two routing fields
	"create_project":   {},
	"delete_project":   {},
	"recover_project":  {},
	"create_namespace": {},
	"delete_namespace": {},
	"namespace_health": {},
	"list_deleted":     {},
}

// TestMCPSurface_EveryToolAboveReadRefusesAReadOnlyPrincipal is the refusal SHAPE, at
// the boundary, for every tool that a read scope must not reach — derived from the
// classification rather than from a list, so it covers whatever is there.
//
// internal/tools/authz_test.go drives the middleware directly, which pins the
// DECISION. This pins what a client receives: an ordinary tool result marked IsError,
// carrying "unauthorized: ...", rather than a JSON-RPC transport error — a distinction
// a caller's error handling depends on and which no Go-level test of the middleware
// can see.
func TestMCPSurface_EveryToolAboveReadRefusesAReadOnlyPrincipal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_EveryToolAboveReadRefusesAReadOnlyPrincipal")()
	cs := surfaceSession(t, librarianConfigured(), "namespace:"+surfaceNS+":r")
	schemas := schemasOf(t, cs)
	for name, lvl := range tools.DeclaredLevels() {
		if lvl == authz.LevelRead {
			continue
		}
		t.Run(name, func(t *testing.T) {
			extra, ok := gatedArgs[name]
			require.True(t, ok,
				"%s is classified at %v but this test has no arguments for it, so its refusal "+
					"is unchecked. Add a line to gatedArgs", name, lvl)

			args := routingArgs(t, schemas, name)
			for k, v := range extra {
				args[k] = v
			}
			res := call(t, cs, name, args)
			require.True(t, res.IsError,
				"a read-only principal was allowed to reach %s, which is classified %v in "+
					"internal/tools/authz.go", name, lvl)
			assert.Contains(t, resultText(res), "unauthorized:",
				"%s refused a read-only principal, but not with the refusal a client can "+
					"recognise", name)
		})
	}

	// And the reverse direction, because the loop above walks the classification and
	// would therefore go SILENT on a tool that was lowered TO read: every tool named in
	// gatedArgs is a tool that changes something or enumerates something privileged, so
	// none of them may be classified read. Without this, lowering write_file to read
	// would simply remove it from the loop, and only internal/tools' table would notice.
	for name := range gatedArgs {
		lvl, ok := tools.DeclaredLevels()[name]
		require.True(t, ok, "%s is in gatedArgs but is not classified at all", name)
		assert.NotEqual(t, authz.LevelRead, lvl,
			"%s is classified READ. It is in this test because it mutates or exposes "+
				"something privileged; at read level any read-scoped caller reaches it", name)
	}

	// The same session, on a read tool: the gate is refusing by LEVEL, not refusing
	// everything. Without this the loop above would still pass if authorization had
	// been turned into a blanket denial.
	res := call(t, cs, "list_files", map[string]any{"namespace": surfaceNS, "project_name": surfaceProj})
	assert.NotContains(t, resultText(res), "unauthorized:",
		"a read-scoped principal was refused a READ tool: the gate is denying by principal "+
			"rather than by level")
}

// TestMCPSurface_TheGatedToolsValidateTheirArgumentsAtTheWire pins that a call missing
// what the tool requires is rejected by the SCHEMA — before the handler, and before
// anything is committed.
//
// The principal here is the super-user, so nothing is refused by authorization: what
// stops these calls is the wire schema alone. That is the layer a handler-direct test
// cannot reach, because it hands the handler a fully-formed Go struct in which "absent"
// and "empty" are the same value.
func TestMCPSurface_TheGatedToolsValidateTheirArgumentsAtTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_TheGatedToolsValidateTheirArgumentsAtTheWire")()
	cs := surfaceSession(t, librarianConfigured(), "")
	schemas := schemasOf(t, cs)
	for name, extra := range gatedArgs {
		if len(extra) == 0 {
			// Requires nothing beyond the two routing fields, so there is nothing to
			// omit — and a call with them would EXECUTE rather than be rejected.
			continue
		}
		t.Run(name, func(t *testing.T) {
			res := call(t, cs, name, routingArgs(t, schemas, name))
			require.True(t, res.IsError,
				"%s accepted a call with none of its required arguments", name)
			assert.Contains(t, resultText(res), "required: missing properties",
				"%s rejected the call, but not as a schema violation — so the tool's own "+
					"required fields are not what stopped it", name)
		})
	}
}

// TestMCPSurface_AskTheLibrarianWithoutABackend: with no librarian configured the
// tool is not registered, and calling it is an unknown-tool error at the TRANSPORT
// rather than an IsError result. That difference is the contract's answer to "what
// happens when the deployment has no model", and it is a different failure shape
// from every other error this surface produces.
func TestMCPSurface_AskTheLibrarianWithoutABackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_AskTheLibrarianWithoutABackend")()
	cs := surfaceSession(t, &config.Config{}, "")
	assert.NotContains(t, listedNames(t, cs), "ask_the_librarian")

	_, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ask_the_librarian",
		Arguments: map[string]any{"namespace": surfaceNS, "project_name": surfaceProj, "question": "anything"},
	})
	require.Error(t, err, "calling an unregistered tool must fail, not return an empty answer")
	assert.Contains(t, err.Error(), `unknown tool "ask_the_librarian"`)
}

// TestMCPSurface_AskTheLibrariansBoundaryNeedsNoModel pins everything about this
// tool that can be pinned without one: that it registers, what its schema promises,
// that a call missing the question never reaches a backend, and that it is gated at
// read level like any other read.
//
// What is left unchecked here is the result itself — which passages the search ranks
// for a question. That is covered without a model by tests/librarian_standin_mcp_test.go
// (the production handler over a real store), and how well the ranking orders a real
// corpus is measured by the live gates of internal/librariansrc, which CI cannot run.
// The division between the boundary here and the result there is deliberate.
func TestMCPSurface_AskTheLibrariansBoundaryNeedsNoModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCPSurface_AskTheLibrariansBoundaryNeedsNoModel")()
	cs := surfaceSession(t, librarianConfigured(), "")

	var tool *mcp.Tool
	for _, tl := range listed(t, cs) {
		if tl.Name == "ask_the_librarian" {
			tool = tl
		}
	}
	require.NotNil(t, tool, "ask_the_librarian must be registered when a librarian is configured")

	// Read as the CLIENT holds it: a map decoded from the schema JSON that crossed
	// the wire, not the server-side Go value. A field absent from this map is a field
	// no client can see, whatever the server's struct says.
	schema, ok := tool.InputSchema.(map[string]any)
	require.True(t, ok, "the client received an input schema of %T, not a JSON object", tool.InputSchema)
	assert.ElementsMatch(t, []any{"project_name", "question"}, schema["required"],
		"the tool's required arguments changed. A client builds its call from this list")
	props, ok := schema["properties"].(map[string]any)
	require.True(t, ok, "the schema carries no properties object")
	for _, p := range []string{"namespace", "project_name", "question", "scope_hint"} {
		assert.Contains(t, props, p, "the schema no longer offers %q", p)
	}
	assert.Equal(t, false, schema["additionalProperties"],
		"the schema must state that unknown arguments are refused, so a client's typo is an "+
			"error rather than an ignored field")

	// A call with no question. Nothing reaches a backend — which is what the
	// unroutable base URL makes visible: were validation not stopping this, the
	// failure would name a refused connection instead.
	res := call(t, cs, "ask_the_librarian", map[string]any{
		"namespace": surfaceNS, "project_name": surfaceProj,
	})
	require.True(t, res.IsError, "a question-less consultation was accepted")
	text := resultText(res)
	assert.Contains(t, text, "required: missing properties")
	assert.Contains(t, text, "question")
	assert.NotContains(t, strings.ToLower(text), "connection refused",
		"the call reached the backend before the schema rejected it")

	// And an unknown argument, which the schema says is refused.
	res = call(t, cs, "ask_the_librarian", map[string]any{
		"namespace": surfaceNS, "project_name": surfaceProj,
		"question": "anything", "temperature": 0.5,
	})
	assert.True(t, res.IsError,
		"an unknown argument was accepted, so a client's typo would be silently ignored")

	// Read level, on the target namespace, like any other read.
	scoped := surfaceSession(t, librarianConfigured(), "namespace:elsewhere:r")
	res = call(t, scoped, "ask_the_librarian", map[string]any{
		"namespace": surfaceNS, "project_name": surfaceProj, "question": "anything",
	})
	require.True(t, res.IsError, "a principal scoped to another namespace consulted this one")
	assert.Contains(t, resultText(res), "unauthorized:")
}
