package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/ingest"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/utils"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/authz"
)

// readBody reads the request's body as the text the storage takes, held once.
//
// io.ReadAll grows its buffer by appending, so a body of n bytes is read through allocations
// that add up to several n with two of them alive together at the end, and the string the
// storage takes is a third copy made from the result. A strings.Builder sized from
// Content-Length is filled in place and hands over its storage as the string: one copy of
// the body, which is what the write needs. A body with no declared length (chunked) grows
// as it comes, as before. The size is a hint and not a limit: a body longer or shorter than
// it is read to its end, and the allocation is address space the kernel commits as the
// bytes arrive.
func readBody(r *http.Request) (string, error) {
	var sb strings.Builder
	if n := r.ContentLength; n > 0 && n < 1<<31 {
		sb.Grow(int(n))
	}
	if _, err := io.Copy(&sb, r.Body); err != nil {
		return "", err
	}
	return sb.String(), nil
}

// UploadRoutePrefix is where the upload route is mounted on the MCP listeners. It is NOT an
// MCP tool and is not served by the MCP handler: the MCP Streamable-HTTP handler caps a
// request body at the SDK's DefaultMaxRequestBodyBytes (4 MiB), and a file put there had to
// be base64-encoded inside a JSON-RPC call to fit that at all.
const UploadRoutePrefix = "/upload/"

// uploadSender is the notify sender of an upload: a constant that no /ws/ui connection id
// ("ws-<seq>") or MCP session id ("mcp:<id>") can equal, so an upload reaches every
// subscriber.
const uploadSender = "upload"

// uploadReply is the JSON body of every upload response.
type uploadReply struct {
	Path        string `json:"path,omitempty"`
	ETag        string `json:"etag,omitempty"`
	CurrentETag string `json:"current_etag,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Message     string `json:"message,omitempty"`
}

// ServeUpload is the route shoka-cli puts a local file through:
//
//	PUT /upload/<namespace>/<project>/<path>      body = the file's raw bytes
//	    If-Match: <etag>                          optional; see below
//
// It is the Web UI's drag-and-drop add (/ws/ui SAVE_FILE with content_encoding "base64")
// reached over plain HTTP, because the WebSocket session is the browser's: it is
// authenticated by a login cookie the CLI does not hold, where the CLI presents the bearer
// it already uses for MCP. Everything after authentication is the Web UI's own code — the
// same format allowlist (ingest), the same no-silent-overwrite guard and the same write
// (saveIngested), the same commit identity (identity.WithUser) — so a file added either way
// is one write, one commit "Update <path>", seen identically by history and search.
//
// A name that already exists is refused (409 with current_etag), exactly as the Web UI's
// CONFLICT frame; the caller confirms by resending with If-Match: <current_etag>.
//
// The body is the file itself, not base64 in JSON, and no size limit is applied here: the
// only bounds are the machine's memory (storage.Write takes the whole content) and any
// proxy in front of the listener. A limit would be invented; none was.
func (m *Manager) ServeUpload(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v uploadReply) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Method != http.MethodPut {
		w.Header().Set("Allow", http.MethodPut)
		reply(http.StatusMethodNotAllowed, uploadReply{Message: "upload is PUT " + UploadRoutePrefix + "<namespace>/<project>/<path>"})
		return
	}
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, UploadRoutePrefix), "/", 3)
	if len(parts) < 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		reply(http.StatusBadRequest, uploadReply{Message: "upload is PUT " + UploadRoutePrefix + "<namespace>/<project>/<path>"})
		return
	}
	namespace, project, path := parts[0], parts[1], parts[2]
	if !utils.IsValidName(namespace) || !utils.IsValidName(project) {
		reply(http.StatusBadRequest, uploadReply{Message: "invalid namespace or project_name: only alphanumeric, hyphen, and underscore are allowed"})
		return
	}

	// The principal rides the request context from the listener's authenticator; an absent
	// one is the unrestricted scope, as for an MCP call and a /ws/ui message.
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if err := authz.Authorize(p.Scope, namespace, project, authz.LevelWrite); err != nil {
		reply(http.StatusForbidden, uploadReply{Message: "unauthorized: " + err.Error()})
		return
	}

	if msg, reason, ok := ingest.CheckFormat(path); !ok {
		reply(http.StatusUnsupportedMediaType, uploadReply{Reason: reason, Message: msg})
		return
	}

	var ifMatch *string
	if v := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`); v != "" {
		ifMatch = &v
	}

	body, err := readBody(r)
	if err != nil {
		reply(http.StatusBadRequest, uploadReply{Message: fmt.Sprintf("reading the request body: %v", err)})
		return
	}

	ctx = identity.WithUser(ctx, identity.User{Name: p.Name, Email: p.Email})
	ctx = notify.WithSender(ctx, uploadSender)
	out := m.saveIngested(ctx, namespace, project, path, body, ifMatch, ifMatch == nil)
	switch {
	case out.conflict != nil:
		reply(http.StatusConflict, uploadReply{Path: out.conflict.Path, CurrentETag: out.conflict.CurrentETag, Message: out.conflict.Message})
	case out.err != nil:
		reply(http.StatusBadRequest, uploadReply{Message: fmt.Sprintf("Failed to save file: %v", out.err)})
	default:
		reply(http.StatusOK, uploadReply{Path: path, ETag: out.etag})
	}
}
