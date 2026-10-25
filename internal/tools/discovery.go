package tools

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
)

type ListFilesSinceInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string `json:"project_name" jsonschema:"required, the name of the project"`
	Since       string `json:"since" jsonschema:"required, an RFC3339 timestamp or a commit hash (exclusive); only files changed after this point are returned"`
}

type ListFilesSinceOutput struct {
	Changes []storage.FileChange `json:"changes"`
}

func ListFilesSinceHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ListFilesSinceInput) (*mcp.CallToolResult, ListFilesSinceOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ListFilesSinceInput) (*mcp.CallToolResult, ListFilesSinceOutput, error) {
		if input.ProjectName == "" || input.Since == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name and since are required"}},
				IsError: true,
			}, ListFilesSinceOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, ListFilesSinceOutput{}, nil
		}

		changes, err := s.ListFilesSince(input.Namespace, input.ProjectName, input.Since)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to list changes: %v", err)}},
				IsError: true,
			}, ListFilesSinceOutput{}, nil
		}

		return nil, ListFilesSinceOutput{Changes: changes}, nil
	}
}

// SearchFilesInput carries no `band`, and its absence is enforced rather than assumed:
// the input schema is inferred from this struct and forbids additional properties, so a
// request naming `band` is REFUSED at the MCP layer before this handler runs
// (TestMCP_SearchFiles_TakesNoBand). It carried one for a day and gave it up on
// 2026-09-04 (open.md BB): this tool returns rows, and a caller that sees every row's
// score and provenance needs nothing from the product to help it ignore one. The band
// is `ask_the_librarian`'s, whose passages carry no score or provenance. What this tool searches at
// is unchanged — storage.SearchFilesHybrid says which band and why.
type SearchFilesInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string `json:"project_name" jsonschema:"required, the name of the project"`
	Query       string `json:"query" jsonschema:"required, the case-insensitive substring to search for"`
	SearchIn    string `json:"search_in,omitempty" jsonschema:"optional, one of 'filename', 'content', or 'both' (default 'both')"`
	Mode        string `json:"mode,omitempty" jsonschema:"optional, 'exact' (default; substring search only, no embedding call) or 'hybrid' (also returns semantically similar files, each result labeled match: exact/semantic/both with a cosine similarity score)"`
	Limit       int    `json:"limit,omitempty" jsonschema:"optional, max number of semantic-only additions in hybrid mode (default 10); exact substring matches are always returned in full"`
	From        string `json:"from,omitempty" jsonschema:"optional, YYYY-MM-DD; only documents on or after this day are searched, where a document's day is the date in its FILENAME when it has one and the day its last commit landed (UTC) when it does not. Absent means no lower bound. A document with neither is outside every range."`
	To          string `json:"to,omitempty" jsonschema:"optional, YYYY-MM-DD; only documents on or before this day are searched, where a document's day is the date in its FILENAME when it has one and the day its last commit landed (UTC) when it does not. Absent means no upper bound."`
}

// SearchFilesOutput carries the matches and, for hybrid mode, two optional
// wrapper fields: Degraded is true when semantic search was requested but the
// embedding backend was unavailable (matches are exact-only); Notice is a
// human-facing hint (a degradation reason, or — on an empty exact result — a
// suggestion to try hybrid). Both are omitempty, so a normal exact-mode response
// serializes byte-identically to before this feature.
type SearchFilesOutput struct {
	Matches  []storage.SearchMatch `json:"matches"`
	Degraded bool                  `json:"degraded,omitempty"`
	Notice   string                `json:"notice,omitempty"`
	// Truncated is true when the search STOPPED rather than ENDED: more documents
	// matched than the answer holds. Absent (false) means the answer is every match
	// there is, which is the ordinary case and the reason it is omitempty — a response
	// that is complete serializes exactly as it did before this field existed.
	//
	// It is a boolean and not a count: counting what was passed over means walking
	// everything the ceiling exists to avoid walking. What a reader does with it is
	// theirs — the two moves that shrink an answer are adding a term and narrowing
	// from/to.
	Truncated bool `json:"truncated,omitempty"`
	// Spread is how spread out the answer's carried `resembles` values are: their
	// standard deviation, over this one answer, on the same (embedder's) scale the
	// values themselves are (docs/contracts/mcp-v1.md#clause-search-spread). Hybrid
	// mode fills it; absent when the answer carries no `resembles` values to
	// measure — a one-row answer, every degraded answer, mode:"exact" — with the
	// same meaning `resembles` absence has: not measured, which is not 0.0. A fact,
	// not a judgement: the contract states no floor, bar or typical value for it.
	Spread *float64 `json:"spread,omitempty"`
	// Unindexed is how many of the project's documents the semantic index does not
	// hold (docs/contracts/mcp-v1.md#clause-search-unindexed). Hybrid mode fills it;
	// absent means the index holds every document of the project, or that its first
	// build has not finished — and that second case is `degraded` with the
	// still-building notice, so the two are never confused.
	//
	// It is NOT `degraded`: a short index is a corpus fact and degraded is a
	// derivation fact, and every notice this door writes ends "returning exact and
	// term matches only", which is false of an answer whose halves both ran. The
	// argument is at storage.HybridSearchResult.Unindexed.
	Unindexed int `json:"unindexed,omitempty"`
}

func SearchFilesHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, SearchFilesInput) (*mcp.CallToolResult, SearchFilesOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input SearchFilesInput) (*mcp.CallToolResult, SearchFilesOutput, error) {
		if input.ProjectName == "" || input.Query == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name and query are required"}},
				IsError: true,
			}, SearchFilesOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, SearchFilesOutput{}, nil
		}

		mode := input.Mode
		if mode == "" {
			mode = "exact"
		}
		switch mode {
		case "exact":
			// Byte-for-byte the original behavior: substring search, walk order, NO
			// embedding call, and none of the new output fields present. It is the
			// PATH that derives it now — one question, one derivation, one answer —
			// and this is where the answer becomes THIS mode's response.
			res, err := s.SearchFiles(input.Namespace, input.ProjectName, input.Query, input.SearchIn, input.From, input.To)
			if err != nil {
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("search failed: %v", err)}},
					IsError: true,
				}, SearchFilesOutput{}, nil
			}
			// The one place mode:"exact" drops the provenance its rows carry. The
			// clause it keeps is docs/contracts/mcp-v1.md#clause-search-exact-output, and what holds it
			// is TestExactModeJSONIsUnchanged, which compares the bytes.
			matches := storage.ExactRows(res.Matches)
			out := SearchFilesOutput{Matches: matches, Truncated: res.Truncated}
			// Discoverability: only when exact found NOTHING and semantic search is
			// configured, hint at hybrid — surfacing the capability exactly at the
			// silent-empty failure it fixes. "Available" is read as "configured" so
			// this path still makes no network/embedding call. Never auto-runs
			// semantic search (the design explicitly recommends against that default).
			if len(matches) == 0 && s.VectorConfigured() {
				out.Notice = `No exact matches. Retry with mode:"hybrid" to include semantically related (non-substring) files.`
			}
			return nil, out, nil
		case "hybrid":
			res, err := s.SearchFilesHybrid(ctx, input.Namespace, input.ProjectName, input.Query, input.SearchIn, input.Limit, input.From, input.To)
			if err != nil {
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("search failed: %v", err)}},
					IsError: true,
				}, SearchFilesOutput{}, nil
			}
			return nil, SearchFilesOutput{
				Matches:   res.Matches,
				Degraded:  res.Degraded,
				Notice:    res.Notice,
				Truncated: res.Truncated,
				Spread:    res.Spread,
				Unindexed: res.Unindexed,
			}, nil
		default:
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid mode: must be 'exact' or 'hybrid'"}},
				IsError: true,
			}, SearchFilesOutput{}, nil
		}
	}
}
