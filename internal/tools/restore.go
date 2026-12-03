package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
)

type RestoreFileAtVersionInput struct {
	Namespace   string  `json:"namespace,omitempty" jsonschema:"optional, the namespace for the project (defaults to 'default')"`
	ProjectName string  `json:"project_name" jsonschema:"required, the name of the project"`
	Path        string  `json:"path" jsonschema:"required, the path to the file to restore"`
	CommitHash  string  `json:"commit_hash" jsonschema:"required, the Git commit hash whose content to restore (as returned by get_history); the file is restored to its content at this commit"`
	IfMatch     *string `json:"if_match,omitempty" jsonschema:"optional, the etag the file is expected to be at now (from read_file); if set and the file has since changed, the restore is rejected with a conflict instead of overwriting. Omit for a blind restore (last-write-wins). Ignored on the no-op path (already at that version)."`
}

type RestoreFileAtVersionOutput struct {
	// Restored is true when a new commit was made; NoChange is true when the content
	// already matched and nothing was done. Exactly one is true on success, so a
	// caller can tell "restored" from "already at that version".
	Restored bool `json:"restored"`
	NoChange bool `json:"no_change"`
	// ETag is the file's current etag: the newly written content's etag when
	// Restored, or the unchanged current etag when NoChange.
	ETag string `json:"etag,omitempty"`
	Path string `json:"path,omitempty"`
	// Commit is the full hash of the commit the file was restored to (the caller may have
	// passed a prefix).
	Commit string `json:"commit,omitempty"`
	// Conflict is true when a supplied if_match did not match; CurrentETag then holds
	// the file's actual current etag (identical shape to write_file, mcp-v1.md § 5).
	Conflict    bool   `json:"conflict,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	Message     string `json:"message,omitempty"`
}

// RestoreFileAtVersionHandler restores a file to a past commit's content as a NEW
// forward commit (never a history rewrite), idempotently: when the requested
// version already equals the current content it performs no write and reports
// no_change. It rides storage.Write, so it needs no index/vector wiring.
func RestoreFileAtVersionHandler(s storage.StorageService) func(context.Context, *mcp.CallToolRequest, RestoreFileAtVersionInput) (*mcp.CallToolResult, RestoreFileAtVersionOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input RestoreFileAtVersionInput) (*mcp.CallToolResult, RestoreFileAtVersionOutput, error) {
		if input.ProjectName == "" || input.Path == "" || input.CommitHash == "" {
			return errResult(&RestoreFileAtVersionOutput{}, "project_name, path, and commit_hash are required")
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return errResult(&RestoreFileAtVersionOutput{}, "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed")
		}

		ctx = withWriteIdentity(ctx, req)
		ctx = notify.WithSender(ctx, mcpSender(req))
		full, rerr := s.ResolveCommit(input.Namespace, input.ProjectName, input.CommitHash)
		if rerr != nil {
			return errResult(&RestoreFileAtVersionOutput{Path: input.Path}, "commit_hash: "+rerr.Error())
		}
		input.CommitHash = full
		etag, changed, err := s.RestoreFileToVersion(ctx, "", input.Namespace, input.ProjectName, input.Path, input.CommitHash, input.IfMatch)
		if err != nil {
			// Distinguishable, actionable messages for the two source-version errors.
			switch {
			case errors.Is(err, storage.ErrRestoreCommitNotFound):
				return errResult(&RestoreFileAtVersionOutput{Path: input.Path}, fmt.Sprintf("commit not found: %s", input.CommitHash))
			case errors.Is(err, storage.ErrRestorePathNotAtCommit):
				return errResult(&RestoreFileAtVersionOutput{Path: input.Path}, fmt.Sprintf("%q did not exist at commit %s; nothing to restore", input.Path, input.CommitHash))
			}
			// An if_match conflict (current_etag) or a project-state refusal (reason) —
			// same shape as write_file (mcp-v1.md § 5); classifyWriteErr distinguishes them.
			if text, currentETag, reason, ok := classifyWriteErr(err); ok {
				return &mcp.CallToolResult{
						Content: []mcp.Content{&mcp.TextContent{Text: text}},
						IsError: true,
					}, RestoreFileAtVersionOutput{
						Path:        input.Path,
						Conflict:    currentETag != "",
						CurrentETag: currentETag,
						Message:     reason,
					}, nil
			}
			return errResult(&RestoreFileAtVersionOutput{Path: input.Path}, fmt.Sprintf("failed to restore file: %v", err))
		}

		if !changed {
			return nil, RestoreFileAtVersionOutput{
				NoChange: true, ETag: etag, Path: input.Path, Commit: input.CommitHash,
				Message: fmt.Sprintf("%s already matches commit %s; nothing to do", input.Path, input.CommitHash),
			}, nil
		}
		return nil, RestoreFileAtVersionOutput{
			Restored: true, ETag: etag, Path: input.Path, Commit: input.CommitHash,
			Message: fmt.Sprintf("Restored %s to its content at commit %s", input.Path, input.CommitHash),
		}, nil
	}
}
