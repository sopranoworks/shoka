package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
)

// Partial-edit MCP tools (backlog B-36): append_to_file and patch_file let an
// agent change a large append-mostly file by sending only the changed span. They
// mirror write_file's handler shape exactly — same identity/sender ctx wiring,
// same if_match conflict + project-state mapping via classifyWriteErr — and add
// one branch for the partial-edit-specific typed errors (a non-unique anchor /
// old_string, or a bad argument combination). Integrity is if_match only; there
// is deliberately no sha256 argument (see the directive §2.4 / the contract).

// classifyPartialEditErr maps the partial-edit-specific typed errors (a
// *storage.MatchError for a zero/ambiguous anchor or old_string, or one of the
// argument-combination sentinels) to a user-facing message. ok is false for any
// other error, so the caller falls through to classifyWriteErr (conflict /
// project-state) and finally a generic failure.
func classifyPartialEditErr(err error) (text string, ok bool) {
	var me *storage.MatchError
	if errors.As(err, &me) {
		return me.Error(), true
	}
	switch {
	case errors.Is(err, storage.ErrFileNotFound):
		return "file not found: append_to_file and patch_file edit an existing file; use write_file to create it", true
	case errors.Is(err, storage.ErrEmptyOldString):
		return "old_string must not be empty", true
	case errors.Is(err, storage.ErrAnchorRequired):
		return "anchor is required when position is 'before' or 'after'", true
	case errors.Is(err, storage.ErrAnchorWithEnd):
		return "anchor must not be set when position is 'end'", true
	case errors.Is(err, storage.ErrInvalidPosition):
		return "invalid position: must be 'end', 'before', or 'after'", true
	}
	return "", false
}

type AppendToFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string  `json:"project_name"`
	Path        string  `json:"path"`
	Content     string  `json:"content" jsonschema:"text to insert verbatim; no newline is added"`
	Position    string  `json:"position,omitempty" jsonschema:"'end' (default), 'before' or 'after' the anchor"`
	Anchor      string  `json:"anchor,omitempty" jsonschema:"text occurring exactly once; content goes immediately before/after it. Required for 'before'/'after', empty for 'end'"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"etag from read_file; if the file has changed since, refused with a conflict and nothing changes"`
}

type AppendToFileOutput struct {
	Message string `json:"message,omitempty"`
	// ETag is the new etag (SHA-256 of the whole file after the insert) on success.
	ETag string `json:"etag,omitempty"`
	// Conflict is true when if_match did not match; CurrentETag then holds the
	// file's actual current etag.
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	// Reason is set on a project-state refusal: "corrupted" | "dangerous" | "write_disabled".
	Reason string `json:"reason,omitempty"`
}

func AppendToFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, AppendToFileInput) (*mcp.CallToolResult, AppendToFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input AppendToFileInput) (*mcp.CallToolResult, AppendToFileOutput, error) {
		if input.ProjectName == "" || input.Path == "" || input.Content == "" {
			return errResult(&AppendToFileOutput{}, "project_name, path, and content are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult(&AppendToFileOutput{}, "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}

		ctx = identity.WithAgent(ctx, agentFromMCP(req))
		ctx = notify.WithSender(ctx, mcpSender(req))
		etag, err := s.AppendToFile(ctx, "", input.Namespace, input.ProjectName, input.Path, input.Content, input.Position, input.Anchor, input.IfMatch)
		if err != nil {
			if text, ok := classifyPartialEditErr(err); ok {
				return errResult(&AppendToFileOutput{}, text)
			}
			if text, conflict, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, AppendToFileOutput{
						Conflict:    conflict != "",
						CurrentETag: conflict,
						Reason:      reason,
					}, nil
			}
			if errors.Is(err, storage.ErrIsDirectory) {
				return errResult(&AppendToFileOutput{}, fmt.Sprintf("failed to append to file: %s/%s/%s is a directory (append_to_file takes a file)", input.Namespace, input.ProjectName, input.Path))
			}
			return errResult(&AppendToFileOutput{}, fmt.Sprintf("failed to append to file: %v", err))
		}
		return nil, AppendToFileOutput{Message: fmt.Sprintf("Appended to %s", input.Path), ETag: etag}, nil
	}
}

type PatchFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string  `json:"project_name"`
	Path        string  `json:"path"`
	OldString   string  `json:"old_string" jsonschema:"exact text to replace; it must occur exactly once, so include enough context"`
	NewString   string  `json:"new_string" jsonschema:"replacement text; may be empty to delete the span"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"etag from read_file; if the file has changed since, refused with a conflict and nothing changes"`
}

type PatchFileOutput struct {
	Message string `json:"message,omitempty"`
	// ETag is the new etag (SHA-256 of the whole file after the replace) on success.
	ETag        string `json:"etag,omitempty"`
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	Reason      string `json:"reason,omitempty"`
	// Unchanged is true when the replacement left the file as it was.
	Unchanged bool `json:"unchanged,omitempty"`
}

func PatchFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, PatchFileInput) (*mcp.CallToolResult, PatchFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input PatchFileInput) (*mcp.CallToolResult, PatchFileOutput, error) {
		// new_string may be empty (a deletion), so it is not required; old_string is.
		if input.ProjectName == "" || input.Path == "" || input.OldString == "" {
			return errResult(&PatchFileOutput{}, "project_name, path, and old_string are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult(&PatchFileOutput{}, "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}

		ctx = identity.WithAgent(ctx, agentFromMCP(req))
		ctx = notify.WithSender(ctx, mcpSender(req))
		done, err := s.PatchFile(ctx, "", input.Namespace, input.ProjectName, input.Path, input.OldString, input.NewString, input.IfMatch)
		if err != nil {
			if text, ok := classifyPartialEditErr(err); ok {
				return errResult(&PatchFileOutput{}, text)
			}
			if text, conflict, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, PatchFileOutput{
						Conflict:    conflict != "",
						CurrentETag: conflict,
						Reason:      reason,
					}, nil
			}
			if errors.Is(err, storage.ErrIsDirectory) {
				return errResult(&PatchFileOutput{}, fmt.Sprintf("failed to patch file: %s/%s/%s is a directory (patch_file takes a file)", input.Namespace, input.ProjectName, input.Path))
			}
			return errResult(&PatchFileOutput{}, fmt.Sprintf("failed to patch file: %v", err))
		}
		return nil, PatchFileOutput{Message: fmt.Sprintf("Patched %s", input.Path), ETag: done.ETag, Unchanged: done.Unchanged}, nil
	}
}

// errResult returns an isError CallToolResult carrying text, plus the zero-valued
// typed output. It keeps the validation/typed-error branches above terse while
// preserving each handler's structured output type.
func errResult[T any](out *T, text string) (*mcp.CallToolResult, T, error) {
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
		IsError: true,
	}, *out, nil
}
