package tools

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
)

// librarianIgnore is the visible-surface ignore set the librarian is given for a
// Shoka project, on top of the guard's always-on ".git/". It hides Shoka's own
// dotfiles (e.g. ".shoka.disposable") so the librarian's view matches Shoka's
// intent. (The guard enforces root-confinement + symlink-skip regardless.)
var librarianIgnore = []string{".shoka*"}

type AskTheLibrarianInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string `json:"project_name" jsonschema:"required, the name of the project to consult"`
	Question    string `json:"question" jsonschema:"required, the natural-language question to find passages for in the project's documents"`
	ScopeHint   string `json:"scope_hint,omitempty" jsonschema:"optional, a sub-path or topic to focus the search on"`
	// Band is the caller's choice of how wide the search gathers before its judge
	// orders and the read cut chooses — see the clause named below, and
	// storage.SearchFilesForAnswer for why this tool is the one that carries it.
	Band string `json:"band,omitempty" jsonschema:"optional, one of 'strong', 'normal' (default) or 'loose': how far from the question a document may sit and still be gathered. 'strong' narrows the material searched; 'loose' lets it consider every document the index holds, bounded by the ranking's own seats; anything else is an error"`
}

// AskTheLibrarianOutput is what semantic search found for the question: its ranked rows, as
// the search path produces them. Nothing in it is written by a model.
type AskTheLibrarianOutput struct {
	// Passages is what the search returned for the question, in rank order. Each row is the
	// reference the search handed the document - its marker `[[ref:N]]`, its path, and whether
	// the text is a read of the document (`read`, the rows of the read cut) or only the snippet
	// the row was listed with (`listed`) - and the text.
	Passages []librarian.Passage `json:"passages,omitempty"`

	// SearchedAndNotFound reports that the search returned no row for the question. It is a
	// successful outcome of a different kind from an error - the search ran and has nothing to
	// show - and a separate field so a calling agent branches on it without parsing text.
	SearchedAndNotFound bool `json:"searched_and_not_found,omitempty"`

	// Unindexed is how many of the project's documents the SEMANTIC INDEX did not hold when
	// this search ran - the rows came from fewer documents than the project has, as of the
	// index build that last finished. It is the same fact `search_files` reports
	// (docs/contracts/mcp-v1.md, clause-search-unindexed), carried out of the search this tool
	// ran; nothing here recounts it. Omitted when zero, and zero says NOTHING: the index holds
	// every document, or no sweep pass has concluded, or the deployment has no semantic half.
	Unindexed int `json:"unindexed,omitempty"`
}

// AskTheLibrarianHandler answers a natural-language question over a Shoka project with what
// semantic search returns for it: the ranked rows, each with its marker, path, status and text,
// in rank order. No model is consulted and nothing is written over the rows. The search runs
// over the project through the read-only, root-confined, ignore-filtered, symlink-skipping
// corpus (enforced in Go); the outer call rides AuthzMiddleware, so the caller still needs the
// namespace/project scope.
func AskTheLibrarianHandler(s *storage.FSGitStorage) func(context.Context, *mcp.CallToolRequest, AskTheLibrarianInput) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, input AskTheLibrarianInput) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
		errResult := func(msg string) (*mcp.CallToolResult, AskTheLibrarianOutput, error) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: msg}},
				IsError: true,
			}, AskTheLibrarianOutput{}, nil
		}

		if input.ProjectName == "" || strings.TrimSpace(input.Question) == "" {
			return errResult("project_name and question are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult("invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}

		root, err := s.ProjectPath(input.Namespace, input.ProjectName)
		if err != nil {
			return errResult(fmt.Sprintf("invalid project: %v", err))
		}

		// The band, read before anything is asked of the corpus: a value that is none of
		// the three is a malformed request and is refused HERE, at the door, rather than
		// deep in a search. Empty is BandNormal, which is what a request that names no band
		// gets (docs/contracts/mcp-v1.md#clause-ask-band).
		band, err := search.ParseBand(input.Band)
		if err != nil {
			return errResult(fmt.Sprintf("invalid band: %v", err))
		}

		question := input.Question
		if h := strings.TrimSpace(input.ScopeHint); h != "" {
			question = fmt.Sprintf("Focus on: %s\n\n%s", h, question)
		}

		corpus := librariansrc.NewCorpus(s, input.Namespace, input.ProjectName).
			WithLogger(s.Logger()).
			WithBand(band)
		if s.VectorConfigured() {
			corpus.WithVectorSearch(s)
		}
		found, serr := librarian.Search(ctx, librarian.Request{
			Question:       question,
			Root:           root,
			IgnorePatterns: librarianIgnore,
			Corpus:         corpus,
		})
		if serr != nil {
			return errResult(fmt.Sprintf("search failed: %v", serr))
		}
		if len(found.Passages) == 0 {
			if lg := s.Logger(); lg != nil {
				lg.Info("ask_the_librarian: searched and did not find",
					"namespace", input.Namespace, "project", input.ProjectName,
					"unindexed", found.Unindexed)
			}
		}
		return nil, AskTheLibrarianOutput{
			Passages:            found.Passages,
			SearchedAndNotFound: len(found.Passages) == 0,
			Unindexed:           found.Unindexed,
		}, nil
	}
}
