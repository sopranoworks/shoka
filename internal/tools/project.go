package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/markdown"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/authz"
)

// filterProjectsByReadScope narrows a list of "<namespace>/<name>" entries to the
// namespaces the request's principal has at least read access on (B-28 stage 3 — the
// deferred stage-2 global-read filter). A super-user (scope "" or "*") keeps every
// entry, so behaviour is unchanged for today's tokens; a namespace-scoped principal
// sees only its granted namespaces. This is result-shaping AFTER the call is
// authorized by the gate (list_projects is a global read), not a second gate.
func filterProjectsByReadScope(ctx context.Context, projects []string) []string {
	p, _ := auth.PrincipalFrom(ctx)
	out := make([]string, 0, len(projects))
	for _, pr := range projects {
		ns, _, _ := strings.Cut(pr, "/")
		if authz.Authorize(p.Scope, ns, "", authz.LevelRead) == nil {
			out = append(out, pr)
		}
	}
	return out
}

type CreateProjectInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
}

type CreateProjectOutput struct {
	Message string `json:"message"`
	Existed bool   `json:"existed,omitempty"` // the project was there already; nothing was created
}

func CreateProjectHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, CreateProjectInput) (*mcp.CallToolResult, CreateProjectOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input CreateProjectInput) (*mcp.CallToolResult, CreateProjectOutput, error) {
		if input.ProjectName == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name is required"}},
				IsError: true,
			}, CreateProjectOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, CreateProjectOutput{}, nil
		}

		// Sender identity so the center does not echo project.create back to an
		// MCP-side subscriber that originated it (2026-06-01 directive). MCP
		// sessions do not subscribe today, so this reaches every /ws/ui client.
		ctx = notify.WithSender(ctx, mcpSender(req))
		created, err := s.CreateProjectCtx(ctx, input.Namespace, input.ProjectName)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to create project: %v", err)}},
				IsError: true,
			}, CreateProjectOutput{}, nil
		}

		return nil, CreateProjectOutput{Message: fmt.Sprintf("Project %s/%s created successfully", input.Namespace, input.ProjectName), Existed: !created}, nil
	}
}

type ListProjectsInput struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"only this namespace; omit for all"`
}

type ListProjectsOutput struct {
	Projects []string `json:"projects"`
}

// ListProjectsHandler returns "<namespace>/<name>" entries. With no namespace
// argument it returns every project across all namespaces; with an explicit
// namespace it returns only that namespace's projects, in the same prefixed
// shape. (Restores the B-13 namespace surface; see B-22.)
func ListProjectsHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ListProjectsInput) (*mcp.CallToolResult, ListProjectsOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ListProjectsInput) (*mcp.CallToolResult, ListProjectsOutput, error) {
		// No namespace → all namespaces, "<ns>/<name>", sorted.
		if input.Namespace == "" {
			projects, err := s.ListAllProjects()
			if err != nil {
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to list projects: %v", err)}},
					IsError: true,
				}, ListProjectsOutput{}, nil
			}
			return nil, ListProjectsOutput{Projects: filterProjectsByReadScope(ctx, projects)}, nil
		}

		// Explicit namespace → only that namespace, same "<ns>/<name>" shape.
		if !utils.IsValidName(input.Namespace) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, ListProjectsOutput{}, nil
		}

		names, err := s.ListProjects(input.Namespace)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to list projects: %v", err)}},
				IsError: true,
			}, ListProjectsOutput{}, nil
		}
		projects := make([]string, 0, len(names))
		for _, name := range names {
			projects = append(projects, input.Namespace+"/"+name)
		}
		return nil, ListProjectsOutput{Projects: filterProjectsByReadScope(ctx, projects)}, nil
	}
}

type ListFilesInput struct {
	Namespace        string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName      string `json:"project_name"`
	Path             string `json:"path,omitempty" jsonschema:"a directory; defaults to the root"`
	IncludeSummaries bool   `json:"include_summaries,omitempty" jsonschema:"also give each file's first heading and frontmatter"`
}

// FileSummary is the per-file frontmatter, first heading, and etag returned by
// list_files when include_summaries is set.
type FileSummary struct {
	Frontmatter map[string]any `json:"frontmatter,omitempty"`
	Heading     string         `json:"heading,omitempty"`
	ETag        string         `json:"etag,omitempty"`
	// ModifiedAt mirrors the top-level ModifiedAt[path] for this file: the
	// working-tree mtime in RFC3339 nanosecond UTC format.
	ModifiedAt string `json:"modified_at,omitempty"`
}

type ListFilesOutput struct {
	Files []string `json:"files"`
	// ModifiedAt maps every entry in Files (directories included, trailing "/")
	// to its working-tree modification time (os.Stat().ModTime()) in RFC3339
	// nanosecond UTC format. Always present.
	ModifiedAt map[string]string `json:"modified_at"`
	// Summaries maps each (non-directory) file name to its frontmatter, heading,
	// etag, and modified_at. Populated only when include_summaries is true.
	Summaries map[string]FileSummary `json:"summaries,omitempty"`
}

func ListFilesHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ListFilesInput) (*mcp.CallToolResult, ListFilesOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ListFilesInput) (*mcp.CallToolResult, ListFilesOutput, error) {
		if input.ProjectName == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name is required"}},
				IsError: true,
			}, ListFilesOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, ListFilesOutput{}, nil
		}

		files, modTimes, err := s.ListFiles(input.Namespace, input.ProjectName, input.Path)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to list files: %v", err)}},
				IsError: true,
			}, ListFilesOutput{}, nil
		}

		// A directory with nothing in it does not exist in Shoka (empty directories are not kept), so a
		// listing of a path that returns nothing is a path that is not there.
		if len(files) == 0 && strings.Trim(input.Path, "/") != "" {
			return toolError(fmt.Sprintf("failed to list files: file not found: %s/%s/%s (list_files shows what exists)", input.Namespace, input.ProjectName, strings.Trim(input.Path, "/"))), ListFilesOutput{}, nil
		}

		// modified_at is always present, keyed by every entry in files, as
		// RFC3339 nanosecond UTC (the working-tree mtime).
		modifiedAt := make(map[string]string, len(files))
		for _, f := range files {
			if t, ok := modTimes[f]; ok {
				modifiedAt[f] = t.UTC().Format(time.RFC3339Nano)
			}
		}

		out := ListFilesOutput{Files: files, ModifiedAt: modifiedAt}

		if input.IncludeSummaries {
			summaries := make(map[string]FileSummary)
			for _, f := range files {
				if strings.HasSuffix(f, "/") {
					continue // directory
				}
				full := filepath.Join(input.Path, f)
				content, etag, rerr := s.ReadFileWithETag(input.Namespace, input.ProjectName, full)
				if rerr != nil {
					continue
				}
				sum := markdown.Parse(content)
				// summaries[<path>].modified_at mirrors the top-level value.
				summaries[f] = FileSummary{Frontmatter: sum.Frontmatter, Heading: sum.Heading, ETag: etag, ModifiedAt: modifiedAt[f]}
			}
			out.Summaries = summaries
		}

		return nil, out, nil
	}
}
