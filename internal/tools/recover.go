package tools

import (
	"context"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/utils"
)

// projectRecoverer is the narrow storage capability recover_project needs: re-derive
// a project's state against the live on-disk git HEAD and re-sync its catalog. The
// concrete *storage.FSGitStorage satisfies it; a narrow interface keeps the tool off
// the broad StorageService surface (the WALInfoProvider/projectResolver pattern).
type projectRecoverer interface {
	ProjectExists(namespace, projectName string) bool
	State(namespace, projectName string) storage.ProjectState
	ResyncToHead(namespace, projectName string) (storage.ProjectState, error)
}

type RecoverProjectInput struct {
	Namespace   string `json:"namespace,omitempty" jsonschema:"defaults to 'default'"`
	ProjectName string `json:"project_name"`
}

type RecoverProjectOutput struct {
	Namespace string `json:"namespace"`
	Project   string `json:"project"`
	State     string `json:"state"`     // resulting state: healthy | corrupted | dangerous
	Recovered bool   `json:"recovered"` // true iff the project was not healthy and now is
	Message   string `json:"message"`   // set when the answer is "nothing to recover"

}

// RecoverProjectHandler re-syncs a project's write-path baseline to the ACTUAL
// on-disk git HEAD and clears a FALSE `corrupted` flag — the in-product recovery for
// a project an external HEAD move (a host `git reset`, an out-of-band landing)
// stranded as unwritable. It is non-destructive: it neither commits nor discards
// working-tree content. A clean-on-disk project is restored to healthy; a project
// with GENUINE uncommitted drift still reports corrupted, and the message points the
// operator at the destructive recover modes (accept-working-tree / accept-head)
// exposed by the Web UI recover action for that case.
func RecoverProjectHandler(s projectRecoverer) func(context.Context, *mcp.CallToolRequest, RecoverProjectInput) (*mcp.CallToolResult, RecoverProjectOutput, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, input RecoverProjectInput) (*mcp.CallToolResult, RecoverProjectOutput, error) {
		if input.ProjectName == "" {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "project_name is required"}},
				IsError: true,
			}, RecoverProjectOutput{}, nil
		}
		if input.Namespace == "" {
			input.Namespace = "default"
		}
		if !utils.IsValidName(input.Namespace) || !utils.IsValidName(input.ProjectName) {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"}},
				IsError: true,
			}, RecoverProjectOutput{}, nil
		}

		if !s.ProjectExists(input.Namespace, input.ProjectName) {
			return toolError("recover_project failed: project not found: " + nsProj(input.Namespace, input.ProjectName)), RecoverProjectOutput{}, nil
		}
		before := s.State(input.Namespace, input.ProjectName)
		state, err := s.ResyncToHead(input.Namespace, input.ProjectName)
		if err != nil {
			return toolError(fmt.Sprintf("recover_project failed: %v", err)), RecoverProjectOutput{}, nil
		}

		// Three answers. Recovered: the project was not healthy and is now. Nothing to recover: it
		// was healthy and is. Could not: it is still corrupted or dangerous, which is a refusal with
		// its reason.
		np := nsProj(input.Namespace, input.ProjectName)
		out := RecoverProjectOutput{Namespace: input.Namespace, Project: input.ProjectName, State: string(state)}
		switch state {
		case storage.StateHealthy:
			if before == storage.StateHealthy {
				out.Message = "nothing to recover: " + np + " is healthy"
			} else {
				out.Recovered = true
			}
			return nil, out, nil
		case storage.StateCorrupted:
			return toolError("could not recover " + np + ": it has genuine uncommitted working-tree drift, not a stale baseline; resolve it from the Web UI recover action (accept-working-tree to adopt the changes, accept-head to discard them)"), out, nil
		case storage.StateDangerous:
			return toolError("could not recover " + np + ": its git repository is unreadable or absent; recovery cannot proceed over MCP"), out, nil
		}
		return toolError("could not recover " + np + ": its state is " + string(state)), out, nil
	}
}
