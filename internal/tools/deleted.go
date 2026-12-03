package tools

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
)

// list_deleted and revive_file are the admin-only deleted-file ops (the 2026-06-18
// deleted-log directive). list_deleted is a cheap O(cap) read of the per-project
// deleted-file log (no git walk); revive_file re-creates a deleted file
// forward-only from the parent of its deletion commit. Both are LevelAdmin,
// namespace-scoped (see internal/tools/authz.go toolLevels) — the recover_project
// authz template.

type ListDeletedInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string `json:"project_name" jsonschema:"required, the name of the project"`
}

// DeletedFileOut is one currently-deleted file in the list_deleted response.
type DeletedFileOut struct {
	Path           string `json:"path"`
	DeletionCommit string `json:"deletion_commit"`
	DeletedAt      string `json:"deleted_at"`
}

type ListDeletedOutput struct {
	Deleted []DeletedFileOut `json:"deleted"`
}

// ListDeletedHandler lists a project's currently-deleted files. Admin-only.
func ListDeletedHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ListDeletedInput) (*mcp.CallToolResult, ListDeletedOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ListDeletedInput) (*mcp.CallToolResult, ListDeletedOutput, error) {
		if input.ProjectName == "" {
			return errResult(&ListDeletedOutput{}, "project_name is required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult(&ListDeletedOutput{}, "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}
		recs, err := s.ListDeleted(input.Namespace, input.ProjectName)
		if err != nil {
			return errResult(&ListDeletedOutput{}, fmt.Sprintf("failed to list deleted files: %v", err))
		}
		out := ListDeletedOutput{Deleted: make([]DeletedFileOut, 0, len(recs))}
		for _, r := range recs {
			out.Deleted = append(out.Deleted, DeletedFileOut{
				Path:           r.Path,
				DeletionCommit: r.DeletionCommit,
				DeletedAt:      r.DeletedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
			})
		}
		return nil, out, nil
	}
}

type ReviveFileInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string  `json:"project_name" jsonschema:"required, the name of the project"`
	Path        string  `json:"path" jsonschema:"required, the within-project path of the deleted file to revive"`
	FromCommit  string  `json:"from_commit,omitempty" jsonschema:"optional, override the deletion commit hash; when omitted the recorded deletion commit (or a name-specified history lookup) is used"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"optional, the etag the target is expected to be at now; if set and stale the revive is rejected with a conflict instead of overwriting. To assert the file is STILL deleted, pass the empty-content etag (sha256 of no bytes). Omit for a blind revive (today's behavior)."`
}

type ReviveFileOutput struct {
	Revived bool   `json:"revived"`
	Path    string `json:"path"`
	// Conflict is true when a supplied if_match did not match; CurrentETag then holds
	// the target's actual current etag (same shape as write_file, contract § 5).
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
}

// ReviveFileHandler re-creates a deleted file forward-only as a new commit.
// Admin-only. A divergence (the deletion commit is gone from git) surfaces as an
// error result, not a silent failure.
func ReviveFileHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, ReviveFileInput) (*mcp.CallToolResult, ReviveFileOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input ReviveFileInput) (*mcp.CallToolResult, ReviveFileOutput, error) {
		if input.ProjectName == "" || input.Path == "" {
			return errResult(&ReviveFileOutput{}, "project_name and path are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult(&ReviveFileOutput{}, "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}
		if input.FromCommit != "" {
			full, rerr := s.ResolveCommit(input.Namespace, input.ProjectName, input.FromCommit)
			if rerr != nil {
				return errResult(&ReviveFileOutput{}, "from_commit: "+rerr.Error())
			}
			input.FromCommit = full
		}
		if err := s.ReviveFile(ctx, input.Namespace, input.ProjectName, input.Path, input.FromCommit, input.IfMatch); err != nil {
			// A stale if_match surfaces as a conflict (current_etag), same shape as
			// write_file (contract § 5); other failures stay generic.
			if text, currentETag, _, ok := classifyWriteErr(err); ok && currentETag != "" {
				return &mcp.CallToolResult{
					Content: []mcp.Content{&mcp.TextContent{Text: text}},
					IsError: true,
				}, ReviveFileOutput{Path: input.Path, Conflict: true, CurrentETag: currentETag}, nil
			}
			return errResult(&ReviveFileOutput{}, fmt.Sprintf("failed to revive file: %v", err))
		}
		return nil, ReviveFileOutput{Revived: true, Path: input.Path}, nil
	}
}
