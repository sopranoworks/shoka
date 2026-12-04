package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/ingest"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
	"github.com/sopranoworks/shoka/pkg/auth"
)

// withWriteIdentity stamps the per-request commit identity on ctx for a mutating
// MCP call: the self-declared agent is the git Author (WithAgent), and, when the
// request is OAuth-authenticated, the bound principal is the git Committer
// (WithCommitter — the B-39 §2.5 decoupling, Author=agent / Committer=principal).
// The principal rides the request context from the auth middleware, propagated to
// the tool handler via the MCP session's connect context. Unauthenticated calls
// carry no principal and fall back to the configured operator (today's behaviour).
func withWriteIdentity(ctx context.Context, req *mcp.CallToolRequest) context.Context {
	ctx = identity.WithAgent(ctx, agentFromMCP(req))
	if p, ok := auth.PrincipalFrom(ctx); ok {
		ctx = identity.WithCommitter(ctx, identity.User{Name: p.Name, Email: p.Email})
	}
	return ctx
}

// workerMetaKey is the Shoka-namespaced key under the MCP initialize _meta where
// a client may declare its Rohrpost worker id.
const workerMetaKey = "shoka/worker-id"

// mcpSender derives the notify sender identity for an MCP write (the 2026-06-01
// sender-exclusion directive). It is the MCP session id, prefixed "mcp:" so it
// can never collide with a /ws/ui connection id ("ws-<seq>") — guaranteeing an
// MCP write reaches every /ws/ui subscriber (none of them is its originator). It
// is also session-stable, so a future MCP-side subscriber would correctly be
// excluded from its own writes. Falls back to a constant "mcp" when no session
// is present (e.g. in tests): still non-colliding, so delivery is unaffected.
func mcpSender(req *mcp.CallToolRequest) string {
	if req == nil || req.Session == nil {
		return "mcp"
	}
	return "mcp:" + req.Session.ID()
}

// agentFromMCP extracts a connecting agent's self-declared identity from the MCP
// session — the client name from initialize clientInfo, and an optional worker
// id from the initialize _meta (the protocol's reserved metadata slot). Both are
// native MCP and additive; a client that declares nothing yields a zero Agent,
// and the configured default applies downstream (internal/identity.Resolve).
func agentFromMCP(req *mcp.CallToolRequest) identity.Agent {
	var a identity.Agent
	if req == nil || req.Session == nil {
		return a
	}
	ip := req.Session.InitializeParams()
	if ip == nil {
		return a
	}
	if ip.ClientInfo != nil {
		a.Name = ip.ClientInfo.Name
	}
	if w, ok := ip.Meta[workerMetaKey].(string); ok {
		a.Worker = w
	}
	return a
}

type ReadFileInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
	Path        string `json:"path"`
}

type ReadFileOutput struct {
	Content string `json:"content"`
	// ETag is an opaque token (the SHA-256 of the content). Pass it as if_match on
	// a subsequent write_file/delete_file to assert the file has not changed. It
	// is NOT a git commit hash and is not valid input to read_file_at_version.
	ETag string `json:"etag"`
}

func ReadFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ReadFileInput) (*mcp.CallToolResult, ReadFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ReadFileInput) (*mcp.CallToolResult, ReadFileOutput, error) {
		if input.ProjectName == "" || input.Path == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name and path are required"}},
				IsError: true,
			}, ReadFileOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, ReadFileOutput{}, nil
		}

		content, etag, err := s.ReadFileWithETag(input.Namespace, input.ProjectName, input.Path)
		if err != nil {
			if text, ok := notAFile(err, "read", input.Namespace, input.ProjectName, input.Path, "read_file takes a file"); ok {
				return toolError(text), ReadFileOutput{}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to read file: %v", err)}},
				IsError: true,
			}, ReadFileOutput{}, nil
		}

		return nil, ReadFileOutput{Content: content, ETag: etag}, nil
	}
}

type WriteFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string  `json:"project_name"`
	Path        string  `json:"path"`
	Content     string  `json:"content" jsonschema:"the file's text itself"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"etag from read_file; if the file has changed since, refused with a conflict and nothing changes"`
	// ContentEncoding selects how 'content' is interpreted. Empty or "utf8" (the
	// default) treats 'content' as the literal file text, unchanged. "base64"
	// decodes 'content' from standard base64 to raw bytes before writing — use it
	// for byte-faithful ingest of an existing file (e.g. shoka-cli file add), since
	// base64 is pure ASCII and survives the JSON wire intact where genuinely
	// non-UTF-8 bytes would otherwise be silently mangled. Regardless of encoding,
	// the destination path's format is restricted to markdown/json/yaml.
	ContentEncoding string `json:"content_encoding,omitempty" jsonschema:"'utf8' (default) or 'base64' (decoded to bytes before writing); the path must be .md, .markdown, .json, .yaml or .yml either way"`
}

// The base64 decode + closed markdown/json/yaml allowlist used on the ingest
// path lives in the shared internal/ingest package, so the MCP write_file tool
// and the WebUI /ws/ui SAVE_FILE handler enforce ONE implementation (no duplicate
// allowlist) — see ingest.DecodeContent.

type WriteFileOutput struct {
	Message string `json:"message,omitempty"`
	// ETag is the new etag (SHA-256 of the written content) on success.
	ETag string `json:"etag,omitempty"`
	// Conflict is true when if_match did not match; CurrentETag then holds the
	// file's actual current etag.
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	// Reason is set on a refusal: a project-state refusal ("corrupted" |
	// "dangerous" | "write_disabled"), or a base64-ingest refusal
	// ("format_rejected" when the path is outside the markdown/json/yaml
	// allowlist | "invalid_encoding" when content_encoding or the base64 content
	// is malformed).
	Reason string `json:"reason,omitempty"`
	// Replaced is true when the write found a file at the path, so that the result can say
	// "replaced" and an overwrite is never silent.
	Replaced bool `json:"replaced,omitempty"`
	// Unchanged is true when that file already held exactly this content.
	Unchanged bool `json:"unchanged,omitempty"`
}

func WriteFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, WriteFileInput) (*mcp.CallToolResult, WriteFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input WriteFileInput) (*mcp.CallToolResult, WriteFileOutput, error) {
		if input.ProjectName == "" || input.Path == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name and path are required"}},
				IsError: true,
			}, WriteFileOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, WriteFileOutput{}, nil
		}

		content, msg, reason, ok := ingest.DecodeContent(input.Path, input.Content, input.ContentEncoding)
		if !ok {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: msg}},
				IsError: true,
			}, WriteFileOutput{Reason: reason}, nil
		}

		ctx = withWriteIdentity(ctx, req)
		ctx = notify.WithSender(ctx, mcpSender(req))
		done, err := s.WriteReporting(ctx, "", input.Namespace, input.ProjectName, input.Path, content, input.IfMatch)
		if err != nil {
			if text, conflict, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, WriteFileOutput{
						Conflict:    conflict != "",
						CurrentETag: conflict,
						Reason:      reason,
					}, nil
			}
			if text, ok := notAFile(err, "write", input.Namespace, input.ProjectName, input.Path, "write_file takes a file"); ok {
				return toolError(text), WriteFileOutput{}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to write file: %v", err)}},
				IsError: true,
			}, WriteFileOutput{}, nil
		}

		return nil, WriteFileOutput{Message: fmt.Sprintf("File %s written successfully", input.Path), ETag: done.ETag, Replaced: done.Existed, Unchanged: done.Unchanged}, nil
	}
}

// classifyWriteErr maps a storage write/delete error to a user message plus the
// structured fields for conflict (current etag) or project-state (reason). ok is
// false for an unrecognised error.
func classifyWriteErr(err error) (text, currentETag, reason string, ok bool) {
	var conflict *storage.VersionConflictError
	if errors.As(err, &conflict) {
		sent := ""
		if conflict.Expected != "" {
			sent = fmt.Sprintf(" (you sent if_match %s)", conflict.Expected)
		}
		return fmt.Sprintf("etag conflict: file is now at %s%s; re-read the file and retry with the current etag", conflict.Current, sent),
			conflict.Current, "", true
	}
	switch {
	case errors.Is(err, storage.ErrProjectDangerous):
		return "project is in a dangerous state (git repository unreadable); recover it before writing", "", "dangerous", true
	case errors.Is(err, storage.ErrProjectCorrupted):
		return "project is in a corrupted state (uncommitted working-tree drift); recover it before writing", "", "corrupted", true
	case errors.Is(err, storage.ErrWriteDisabled):
		return "writes are temporarily disabled (write-ahead log is full); retry once it drains", "", "write_disabled", true
	}
	return "", "", "", false
}

type DeleteFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string  `json:"project_name"`
	Path        string  `json:"path"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"etag from read_file; if the file has changed since, refused with a conflict"`
}

type DeleteFileOutput struct {
	Message     string `json:"message,omitempty"`
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

func DeleteFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, DeleteFileInput) (*mcp.CallToolResult, DeleteFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input DeleteFileInput) (*mcp.CallToolResult, DeleteFileOutput, error) {
		if input.ProjectName == "" || input.Path == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name and path are required"}},
				IsError: true,
			}, DeleteFileOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, DeleteFileOutput{}, nil
		}

		ctx = withWriteIdentity(ctx, req)
		ctx = notify.WithSender(ctx, mcpSender(req))
		err := s.Delete(ctx, "", input.Namespace, input.ProjectName, input.Path, input.IfMatch)
		if err != nil {
			if text, conflict, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, DeleteFileOutput{
						Conflict:    conflict != "",
						CurrentETag: conflict,
						Reason:      reason,
					}, nil
			}
			if errors.Is(err, storage.ErrFileNotFound) {
				return toolError(fmt.Sprintf("failed to delete file: file not found: %s/%s/%s (list_files shows what exists)", input.Namespace, input.ProjectName, input.Path)), DeleteFileOutput{}, nil
			}
			if errors.Is(err, storage.ErrIsDirectory) {
				return toolError(fmt.Sprintf("failed to delete file: %s/%s/%s is a directory (delete_file takes a file)", input.Namespace, input.ProjectName, input.Path)), DeleteFileOutput{}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to delete file: %v", err)}},
				IsError: true,
			}, DeleteFileOutput{}, nil
		}

		return nil, DeleteFileOutput{Message: fmt.Sprintf("File %s deleted successfully", input.Path)}, nil
	}
}

type MoveFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string  `json:"project_name"`
	SourcePath  string  `json:"source_path"`
	TargetPath  string  `json:"target_path"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"etag of the target when it exists (an explicit overwrite), else of the source; a move never overwrites without it"`
}

type MoveFileOutput struct {
	Message string `json:"message,omitempty"`
	// NewETag is the destination's etag (SHA-256 of the moved content) on success.
	NewETag string `json:"new_etag,omitempty"`
	// LinksRewritten is the number of internal markdown links updated to point at
	// the new path. Link auto-update on move is currently DISABLED (backlog B-33,
	// 2026-06-03), so this is ALWAYS 0; the field is retained in the shape (no
	// omitempty — always emitted as 0) so re-enabling it later is additive, not a
	// contract change. See storage.rewriteInboundLinksForMove (re-enablement seam).
	LinksRewritten int `json:"links_rewritten"`
	// Conflict is true when if_match did not match (or the target exists and no
	// if_match was given); CurrentETag then holds the relevant file's current etag.
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	// Reason is set on a project-state refusal: "corrupted" | "dangerous" | "write_disabled".
	Reason string `json:"reason,omitempty"`
}

func MoveFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, MoveFileInput) (*mcp.CallToolResult, MoveFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input MoveFileInput) (*mcp.CallToolResult, MoveFileOutput, error) {
		if input.ProjectName == "" || input.SourcePath == "" || input.TargetPath == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name, source_path, and target_path are required"}},
				IsError: true,
			}, MoveFileOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, MoveFileOutput{}, nil
		}

		ctx = withWriteIdentity(ctx, req)
		ctx = notify.WithSender(ctx, mcpSender(req))
		newEtag, links, err := s.Move(ctx, "", input.Namespace, input.ProjectName, input.SourcePath, input.TargetPath, input.IfMatch)
		if err != nil {
			if text, conflict, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, MoveFileOutput{
						Conflict:    conflict != "",
						CurrentETag: conflict,
						Reason:      reason,
					}, nil
			}
			at, takes := input.TargetPath, "move_file takes a file path as its target"
			if errors.Is(err, storage.ErrMoveSource) {
				at, takes = input.SourcePath, "move_file takes a file"
			}
			if text, ok := notAFile(err, "move", input.Namespace, input.ProjectName, at, takes); ok {
				return toolError(text), MoveFileOutput{}, nil
			}
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to move file: %v", err)}},
				IsError: true,
			}, MoveFileOutput{}, nil
		}

		return nil, MoveFileOutput{
			Message:        fmt.Sprintf("File moved from %s to %s", input.SourcePath, input.TargetPath),
			NewETag:        newEtag,
			LinksRewritten: links,
		}, nil
	}
}

type GetHistoryInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
	Path        string `json:"path,omitempty" jsonschema:"a file; omit for the project's history"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum entries (default 10)"`
	Since       string `json:"since,omitempty" jsonschema:"RFC3339 timestamp or commit hash (exclusive): only later commits"`
}

// filterHistorySince keeps only commits after the given point, which may be an
// RFC3339 timestamp or a commit hash (exclusive).
func filterHistorySince(commits []storage.CommitInfo, since string) []storage.CommitInfo {
	if t, err := time.Parse(time.RFC3339, since); err == nil {
		out := []storage.CommitInfo{}
		for _, c := range commits {
			if c.Date.After(t) {
				out = append(out, c)
			}
		}
		return out
	}
	out := []storage.CommitInfo{}
	for _, c := range commits {
		if c.Hash == since || strings.HasPrefix(c.Hash, since) {
			break
		}
		out = append(out, c)
	}
	return out
}

type GetHistoryOutput struct {
	History []storage.CommitInfo `json:"history"`
}

func GetHistoryHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, GetHistoryInput) (*mcp.CallToolResult, GetHistoryOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input GetHistoryInput) (*mcp.CallToolResult, GetHistoryOutput, error) {
		if input.ProjectName == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name is required"}},
				IsError: true,
			}, GetHistoryOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		limit := input.Limit
		if limit <= 0 {
			limit = 10
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, GetHistoryOutput{}, nil
		}

		// When 'since' is set, fetch the full history then filter and truncate so
		// the limit applies to the post-filter result.
		fetchLimit := limit
		if input.Since != "" {
			fetchLimit = 0
		}

		history, err := s.GetHistory(ctx, input.Namespace, input.ProjectName, input.Path, fetchLimit)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to get history: %v", err)}},
				IsError: true,
			}, GetHistoryOutput{}, nil
		}

		if input.Since != "" {
			since := input.Since
			if _, terr := time.Parse(time.RFC3339, since); terr != nil {
				full, rerr := s.ResolveCommit(input.Namespace, input.ProjectName, since)
				if rerr != nil {
					return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: "invalid 'since': " + rerr.Error()}},
						IsError: true,
					}, GetHistoryOutput{}, nil
				}
				since = full
			}
			history = filterHistorySince(history, since)
			if len(history) > limit {
				history = history[:limit]
			}
		}

		return nil, GetHistoryOutput{History: history}, nil
	}
}

type ReadFileAtVersionInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
	Path        string `json:"path"`
	CommitHash  string `json:"commit_hash"`
}

type ReadFileAtVersionOutput struct {
	Content string `json:"content"`
}

func ReadFileAtVersionHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ReadFileAtVersionInput) (*mcp.CallToolResult, ReadFileAtVersionOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ReadFileAtVersionInput) (*mcp.CallToolResult, ReadFileAtVersionOutput, error) {
		if input.ProjectName == "" || input.Path == "" || input.CommitHash == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name, path, and commit_hash are required"}},
				IsError: true,
			}, ReadFileAtVersionOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, ReadFileAtVersionOutput{}, nil
		}

		content, err := s.ReadFileAtVersion(input.Namespace, input.ProjectName, input.Path, input.CommitHash)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to read file at version: %v", err)}},
				IsError: true,
			}, ReadFileAtVersionOutput{}, nil
		}

		return nil, ReadFileAtVersionOutput{Content: content}, nil
	}
}

type GetDiffInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
	Path        string `json:"path"`
	FromHash    string `json:"from_hash"`
	ToHash      string `json:"to_hash"`
}

// GetDiffOutput carries the structured diff of one file between two explicit
// versions. When a cap is hit the diff is omitted and Diff.Suppressed
// (binary/too_large/timeout) says why — never an empty diff masquerading as "no
// changes".
type GetDiffOutput struct {
	Diff storage.FileDiff `json:"diff"`
}

// GetDiffHandler is a THIN wrapper over the lock-free storage.DiffVersions: it
// validates args and returns the structured FileDiff for one file between two
// explicit commit hashes. All diffing / caps / immutable-object / lock-free
// behaviour is inherited from phase 1 unchanged (Anchor 1: go-git stays in
// internal/storage). Version hashes come from get_history. The single-file model
// (Shoka commits one file per commit) means this diffs ONE file's two versions.
func GetDiffHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, GetDiffInput) (*mcp.CallToolResult, GetDiffOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input GetDiffInput) (*mcp.CallToolResult, GetDiffOutput, error) {
		if input.ProjectName == "" || input.Path == "" || input.FromHash == "" || input.ToHash == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name, path, from_hash, and to_hash are required"}},
				IsError: true,
			}, GetDiffOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}

		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, GetDiffOutput{}, nil
		}

		diff, err := s.DiffVersions(ctx, input.Namespace, input.ProjectName, input.Path, input.FromHash, input.ToHash)
		if err != nil {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("failed to diff versions: %v", err)}},
				IsError: true,
			}, GetDiffOutput{}, nil
		}

		return nil, GetDiffOutput{Diff: diff}, nil
	}
}
