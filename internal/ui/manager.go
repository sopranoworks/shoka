package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/ingest"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/authz"
	"github.com/sopranoworks/shoka/pkg/uiws"
)

// MessageType is the /ws/ui frame discriminator. The transport + auth/user/OAuth core
// message types live in pkg/uiws (uiws.MessageType); this alias lets the document
// message constants below — and the dispatch switch's document cases — stay unqualified
// while remaining the same type as the core constants (uiws.MsgAccountGet, …).
type MessageType = uiws.MessageType

const (
	GetProjects MessageType = "GET_PROJECTS"
	GetTree     MessageType = "GET_TREE"
	ReadFile    MessageType = "READ_FILE"
	WriteDraft  MessageType = "WRITE_DRAFT"
	SaveFile    MessageType = "SAVE_FILE"
	SaveAck     MessageType = "SAVE_ACK"
	// MsgConflict reports an optimistic-concurrency conflict on SAVE_FILE: the
	// caller's if_match did not match the file's current etag. Distinct from the
	// generic Error frame so a client can branch on "this is a conflict" (it
	// carries the current etag) without parsing a free-form error string.
	MsgConflict      MessageType = "CONFLICT"
	MsgCreateProject MessageType = "CREATE_PROJECT"
	// B-28 ns/proj management part 1: the destructive + identity ops. Project
	// create/delete = admin on the target namespace; namespace create/delete =
	// super-user only (gated via authz.IsSuperUser in the gate, see wsSuperUserOps).
	MsgDeleteProject   MessageType = "DELETE_PROJECT"
	MsgCreateNamespace MessageType = "CREATE_NAMESPACE"
	MsgDeleteNamespace MessageType = "DELETE_NAMESPACE"
	// B-28 stage B: managed-namespace health (read, admin-filtered) + the recovery
	// actions (drop_missing / clean_orphaned / adopt).
	MsgNamespaceHealth  MessageType = "NAMESPACE_HEALTH"
	MsgNamespaceRecover MessageType = "NAMESPACE_RECOVER"
	// MsgMoveProject moves a project between namespaces (B-28 project move) — super-user only.
	MsgMoveProject MessageType = "MOVE_PROJECT"
	// B-28 ns/proj rename: RENAME_PROJECT renames a project within its namespace (admin on the
	// namespace — wsLevels), RENAME_NAMESPACE relabels a whole namespace (super-user —
	// wsSuperUserOps).
	MsgRenameProject   MessageType = "RENAME_PROJECT"
	MsgRenameNamespace MessageType = "RENAME_NAMESPACE"
	// MsgSearchFiles requests a project-scoped full-text/filename search and
	// MsgSearchResult carries the matches back. Search is read-only and
	// project-scoped, mirroring READ_FILE.
	MsgSearchFiles  MessageType = "SEARCH_FILES"
	MsgSearchResult MessageType = "SEARCH_RESULT"
	// MsgMoveFile renames/moves a file within a project; MsgMoveAck carries the
	// result back (new etag + an always-0 links_rewritten count).
	MsgMoveFile MessageType = "MOVE_FILE"
	MsgMoveAck  MessageType = "MOVE_ACK"
	// MsgDeleteFile removes a file; MsgDeleteAck carries the deleted path back. It
	// wires the EXISTING storage.Delete (git-tracked hard-remove, recoverable via
	// History). It carries an optional if_match: a stale etag yields the SAME
	// CONFLICT frame SAVE_FILE/MOVE_FILE use.
	MsgDeleteFile MessageType = "DELETE_FILE"
	MsgDeleteAck  MessageType = "DELETE_ACK"
	// MsgListDeleted lists a project's currently-deleted files (a cheap O(cap) read of
	// the per-project deleted-file log); MsgReviveFile re-creates one deleted file
	// forward-only; MsgReviveAck carries the revived path back. Both are ADMIN-ONLY.
	MsgListDeleted MessageType = "LIST_DELETED"
	MsgReviveFile  MessageType = "REVIVE_FILE"
	MsgReviveAck   MessageType = "REVIVE_ACK"
	// MsgRecoverProject is the in-product recovery for a project stuck in `corrupted`:
	// it re-syncs the write-path baseline to the ACTUAL on-disk git HEAD and clears a
	// FALSE corrupted flag. MsgRecoverAck carries the resulting state back. It wires
	// storage.ResyncToHead — NON-DESTRUCTIVE.
	MsgRecoverProject MessageType = "RECOVER_PROJECT"
	MsgRecoverAck     MessageType = "RECOVER_ACK"
	// MsgNotify carries one notify.Event pushed from the server to the browser (the
	// 2026-05-31 auto-refresh directive). It rides the same {type,payload} envelope.
	// The wire string is single-sourced in pkg/uiws (the D6 promotion); it is
	// re-exported here as an alias so the document handlers/tests reference it
	// unqualified while the literal "NOTIFY" is declared exactly once.
	MsgNotify = uiws.MsgNotify
	// MsgLibrarianStatus returns the cached ask_the_librarian snapshot - whether the tool is
	// on, and the embedding and ranking roles' health; MsgRefreshLibrarianStatus re-probes the
	// two roles and returns the fresh snapshot. Both carry a LibrarianStatus payload and are
	// admin-only (they expose config validity, never the API key).
	MsgLibrarianStatus        MessageType = "LIBRARIAN_STATUS"
	MsgRefreshLibrarianStatus MessageType = "REFRESH_LIBRARIAN_STATUS"
	// MsgReloadLibrarianConfig re-reads the config FILE and installs the embedding role and the
	// ranking judge from it without a restart - the operator's edit to the authoritative YAML
	// is the persistence (Shoka never WRITES config). It mutates server-global runtime state,
	// so it is super-user-gated (stricter than the admin reads above). Returns a
	// LibrarianStatus payload: the new snapshot on success, or the detail of why the file could
	// not be applied.
	MsgReloadLibrarianConfig MessageType = "RELOAD_LIBRARIAN_CONFIG"
	// MsgServerNetworkInfo returns the server's network endpoints (listen addresses,
	// external URLs, protocols, status). Read-level, global — any authenticated user
	// may see how to connect.
	MsgServerNetworkInfo MessageType = "SERVER_NETWORK_INFO"
)

// NetworkElement is one server network endpoint in the SERVER_NETWORK_INFO response.
// Shoka populates HTTP + MCP entries; consumers (GitYard) add their own via the
// NetworkInfoProvider extension point.
type NetworkElement struct {
	Label         string `json:"label"`
	Protocol      string `json:"protocol"`
	ListenAddress string `json:"listen_address"`
	ExternalURL   string `json:"external_url,omitempty"`
	Status        string `json:"status"`
	Description   string `json:"description,omitempty"`
}

type CreateProjectPayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
}

type GetTreePayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
}

type ReadFilePayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
}

type WriteDraftPayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	Content     string `json:"content"`
}

type SaveFilePayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	Content     string `json:"content"`
	// IfMatch, when non-empty, enables optimistic concurrency: the write succeeds
	// only if the file's current etag equals it, otherwise a CONFLICT frame is
	// returned. Omitted by callers that have not adopted versioning — those writes
	// take the unchecked path, preserving the pre-versioning behaviour.
	IfMatch string `json:"if_match,omitempty"`
	// ContentEncoding selects how Content is interpreted, identical to the MCP
	// write_file tool: empty/"utf8" is literal text (the existing editor/create
	// behaviour, unchanged); "base64" decodes Content from base64 to raw bytes via
	// the shared ingest helper, enforcing the closed markdown/json/yaml allowlist.
	ContentEncoding string `json:"content_encoding,omitempty"`
}

// ConflictPayload is the CONFLICT frame's body: the path that conflicted and the
// file's current etag, so the client can re-base its edit without parsing the error.
type ConflictPayload struct {
	Path        string `json:"path"`
	CurrentETag string `json:"current_etag"`
	Message     string `json:"message"`
}

// SearchFilesPayload is the SEARCH_FILES request body. SearchIn is optional and
// defaults to "both" (filename + content) in the storage layer.
type SearchFilesPayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	Query       string `json:"query"`
	SearchIn    string `json:"search_in,omitempty"`
	// From and To narrow the search to the documents whose day falls in [from, to], as
	// YYYY-MM-DD. A document's day is the date in its FILENAME when it carries one, and
	// the day its last commit landed (UTC) when it does not. Either end may be absent,
	// which leaves that end open; a document with neither is outside every range. An
	// unparseable or crossed range is refused rather than ignored.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
}

// MoveFilePayload is the MOVE_FILE request body. IfMatch validates the target's etag
// when the target exists (explicit overwrite), otherwise the source's etag.
type MoveFilePayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	SourcePath  string `json:"source_path"`
	TargetPath  string `json:"target_path"`
	IfMatch     string `json:"if_match,omitempty"`
}

// MoveAckPayload is the MOVE_ACK frame's body. LinksRewritten is currently always 0
// (a move is a pure path change); the field is reserved for the future reverse-link
// index re-enablement (B-33/B-34).
type MoveAckPayload struct {
	SourcePath     string `json:"source_path"`
	TargetPath     string `json:"target_path"`
	NewETag        string `json:"new_etag"`
	LinksRewritten int    `json:"links_rewritten"`
}

// DeleteFilePayload is the DELETE_FILE request body. IfMatch carries the same
// optimistic-concurrency semantic as SAVE_FILE.
type DeleteFilePayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
	Path        string `json:"path"`
	IfMatch     string `json:"if_match,omitempty"`
}

// DeleteAckPayload is the DELETE_ACK frame's body: the path that was deleted.
type DeleteAckPayload struct {
	Path string `json:"path"`
}

// RecoverProjectPayload is the RECOVER_PROJECT request body.
type RecoverProjectPayload struct {
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
}

// RecoverAckPayload is the RECOVER_ACK frame's body: the project's resulting health
// after the re-sync.
type RecoverAckPayload struct {
	Namespace string `json:"namespace"`
	Project   string `json:"project"`
	State     string `json:"state"`
	Recovered bool   `json:"recovered"`
	Message   string `json:"message"`
}

// SearchResultPayload is the SEARCH_RESULT frame's body: the matches, each a
// {path, snippet}. The slice is always non-nil so the client receives [] on no match.
type SearchResultPayload struct {
	Matches []storage.SearchMatch `json:"matches"`
	// Truncated is true when more documents matched than the answer holds — the
	// search STOPPED rather than ENDED. Omitted when false, so a complete result
	// serializes exactly as it did before this field existed.
	Truncated bool `json:"truncated,omitempty"`
	// Spread is the answer's own figure — the standard deviation of the
	// `resembles` values its rows carry (docs/contracts/mcp-v1.md#clause-search-spread).
	// Carried structurally so this payload is the answer, but this frame's route is
	// mode:"exact", which measures no cosines: the field is honestly absent here
	// today, and the web client does not render it.
	Spread *float64 `json:"spread,omitempty"`
}

type FileNode struct {
	Name       string     `json:"name"`
	Path       string     `json:"path"`
	IsDir      bool       `json:"isDir"`
	ModifiedAt string     `json:"modifiedAt,omitempty"`
	Children   []FileNode `json:"children,omitempty"`
}

// Administrator authorization for the OAUTH_*/ADMIN_* management requests is enforced by
// the single dispatch gate (Client.Gate over the merged level table; those ops are
// admin-level in uiws.CoreLevels) — there is no separate admin seam.

type Manager struct {
	// CoreHandlers is the embedded auth/user/OAuth slice (the 2026-06-21 extraction,
	// now living in pkg/uiws): it owns the user + OAuth stores and the ACCOUNT_*/
	// ADMIN_*/OAUTH_* handlers. Embedding a pointer (so the setters mutate the shared
	// holder) promotes every core method/field onto *Manager, so the dispatch switch,
	// the SetUserStore/SetOAuthStore wiring in cmd/shoka, and the tests reach them
	// exactly as before — Shoka's behaviour is unchanged. The holder needs NO
	// StorageService, so the slice is independently constructible by a second program.
	*uiws.CoreHandlers
	storage storage.StorageService
	drafts  *drafts.Manager
	notify  *notify.Center
	// librarian is the librarian's configuration and its health, asked rather than
	// assembled. It is ONE collaborator because the librarian is one subsystem: it was
	// four (a status checker, a reload closure, a base-URL closure, an embedding-status
	// closure) plus a step-budget getter/setter, each nil-checked at its own handler,
	// which is a subsystem that can be half-wired — three set and one nil — and a status
	// card assembled from three sources that could disagree.
	//
	// nil is still a state: the manager is embedded by programs with no librarian at all
	// (see unwiredLibrarian). That is the same optional-collaborator shape
	// networkInfoProvider has for the network subsystem, one field for one subsystem, and
	// it is asked in exactly one place.
	librarian           Librarian
	networkInfoProvider func() []NetworkElement
	originChecker       func(*http.Request) bool
	// holdBeforeSubscribe is a TEST SEAM: when set (only by tests in this package; nil in every
	// build that serves), ServeHTTP calls it after the upgrade and before it subscribes to the
	// notification center, so a test can hold exactly the window in which a published event
	// reaches nobody.
	holdBeforeSubscribe func()
	upgrader            websocket.Upgrader
	notifyDrops         atomic.Int64
	// connSeq assigns each connection a unique sender id ("ws-<seq>"). Atomic so
	// concurrent upgrades never collide on an id.
	connSeq atomic.Uint64
	// levels / superOps are the merged /ws/ui authorization tables passed to
	// client.Gate on every message: uiws.CoreLevels (the auth/user/OAuth core rows)
	// unioned with the document rows (wsLevels), plus the super-user-only ops
	// (wsSuperUserOps). Built once in NewManager. The union is asserted byte-equal to
	// the pre-extraction single wsLevels table by the gate-equivalence test, so the
	// gating decision is unchanged.
	levels   map[MessageType]uiws.Op
	superOps map[MessageType]bool
}

// NewManager builds the /ws/ui manager. notifyCenter may be nil (e.g. in tests);
// when nil, no NOTIFY events are pushed but every other message works unchanged.
func NewManager(s storage.StorageService, d *drafts.Manager, notifyCenter *notify.Center) *Manager {
	core := &uiws.CoreHandlers{}
	m := &Manager{
		CoreHandlers: core,
		storage:      s,
		drafts:       d,
		notify:       notifyCenter,
	}
	core.SetOnOAuthChange(func() {
		notifyCenter.Notify("oauth.change", "oauth", "")
	})
	// Merge the core rows (pkg/uiws) with the document rows into the single gate table,
	// exactly reproducing the pre-extraction wsLevels (see the equivalence test).
	m.levels = make(map[MessageType]uiws.Op, len(uiws.CoreLevels)+len(wsLevels))
	for k, v := range uiws.CoreLevels {
		m.levels[k] = v
	}
	for k, v := range wsLevels {
		m.levels[k] = v
	}
	m.superOps = wsSuperUserOps
	m.upgrader = websocket.Upgrader{
		CheckOrigin: func(r *http.Request) bool {
			if m.originChecker != nil {
				return m.originChecker(r)
			}
			return true
		},
	}
	return m
}

// SetOriginChecker installs a WebSocket origin policy. When unset (the default),
// all origins are accepted.
func (m *Manager) SetOriginChecker(fn func(*http.Request) bool) {
	m.originChecker = fn
}

// The OAuth/user store setters (SetOAuthStore/SetOAuthSelfIssuer/SetUserStore) live on
// the embedded *uiws.CoreHandlers and are promoted onto *Manager, so cmd/shoka and the
// tests call m.SetOAuthStore/… unchanged.

// NotifyDrops reports how many notify events were dropped because a client's
// send buffer was full (observability; used by tests).
func (m *Manager) NotifyDrops() int64 { return m.notifyDrops.Load() }

// userIdentity returns the owning-user identity for a web write. When the connection
// carries an authenticated session principal (B-28 stage 1), the logged-in user's
// email is the git Author (email = account = git author). Otherwise it returns the
// empty User, which identity.Resolve fills with the configured single operator — the
// pre-login behaviour, preserved so an empty user store is never locked out. It reads
// the connection's exported principal (the uiws.Client carries it; identity is the
// document/git concern and stays in internal/ui, never in pkg/uiws).
func userIdentity(c *uiws.Client) identity.User {
	if c.HasPrincipal() {
		p := c.Principal()
		return identity.User{Name: p.Name, Email: p.Email}
	}
	return identity.User{}
}

// wsLevels is the DOCUMENT half of the /ws/ui authorization table (the core half is
// uiws.CoreLevels; NewManager unions them). Reads need read; content mutations need
// write; project recovery and the ns/proj admin ops need admin. A message absent from
// the merged table fails CLOSED at admin (global) in the gate.
var wsLevels = map[MessageType]uiws.Op{
	GetProjects: {Level: authz.LevelRead, Global: true}, // global: lists every namespace
	// The scope forms are admin forms; the answer is about a string the caller is about to
	// store, and what exists is what the caller may read.
	ScopeAnalyze:   {Level: authz.LevelAdmin, Global: true},
	ScopeComplete:  {Level: authz.LevelAdmin, Global: true},
	GetTree:        {Level: authz.LevelRead, Global: false},
	ReadFile:       {Level: authz.LevelRead, Global: false},
	MsgSearchFiles: {Level: authz.LevelRead, Global: false},
	MsgGetHistory:  {Level: authz.LevelRead, Global: false},
	MsgGetFileAt:   {Level: authz.LevelRead, Global: false},
	MsgGetDiff:     {Level: authz.LevelRead, Global: false},

	WriteDraft:    {Level: authz.LevelWrite, Global: false},
	SaveFile:      {Level: authz.LevelWrite, Global: false},
	MsgMoveFile:   {Level: authz.LevelWrite, Global: false},
	MsgDeleteFile: {Level: authz.LevelWrite, Global: false},

	// Project create/delete = admin on the target namespace (B-28; create RAISED from
	// write). The namespace ops (CREATE/DELETE_NAMESPACE) are super-user only —
	// wsSuperUserOps, not this namespace-targeted table.
	MsgCreateProject: {Level: authz.LevelAdmin, Global: false},
	MsgDeleteProject: {Level: authz.LevelAdmin, Global: false},

	// RENAME_PROJECT = admin on the namespace (looser than MOVE_PROJECT, super-user).
	MsgRenameProject: {Level: authz.LevelAdmin, Global: false},

	MsgRecoverProject: {Level: authz.LevelAdmin, Global: false},

	// Deleted-file log ops: admin on the target namespace.
	MsgListDeleted: {Level: authz.LevelAdmin, Global: false},
	MsgReviveFile:  {Level: authz.LevelAdmin, Global: false},

	// Health read = admin-somewhere (global admin target; the handler filters to the
	// principal's admin namespaces). Recovery = admin on the target namespace (the
	// handler tightens whole-namespace actions to super-user).
	MsgNamespaceHealth:  {Level: authz.LevelAdmin, Global: true},
	MsgNamespaceRecover: {Level: authz.LevelAdmin, Global: false},

	// Librarian health is server-global config validity (admin-somewhere reads it;
	// the handler exposes no secret). Refresh makes one real API call, so it is
	// gated the same as the read.
	MsgLibrarianStatus:        {Level: authz.LevelAdmin, Global: true},
	MsgRefreshLibrarianStatus: {Level: authz.LevelAdmin, Global: true},

	MsgServerNetworkInfo: {Level: authz.LevelRead, Global: true},
}

// wsSuperUserOps are the /ws/ui messages that require a SUPER-USER (wildcard admin), not
// merely admin-on-a-namespace — namespace create/delete/move/rename (B-28). They are
// gated via authz.IsSuperUser, checked FIRST, and are deliberately absent from the level
// tables. They are all document ops (the auth/user/OAuth core contributes none).
var wsSuperUserOps = map[MessageType]bool{
	MsgCreateNamespace:       true,
	MsgDeleteNamespace:       true,
	MsgMoveProject:           true,
	MsgRenameNamespace:       true, // a namespace rename relabels the whole namespace + all its grants
	MsgReloadLibrarianConfig: true, // swaps the live librarian client (server-global runtime state)
}

// notifyEventNamespace returns the namespace a NOTIFY event's delivery must be
// authorized against, and whether the event is namespace-scoped at all. Every
// storage event targets "<namespace>/<project>" (file/project/catalog/lostfound
// events) or a bare "<namespace>" (a namespace-level event such as
// namespace.rename), so the namespace is the target up to the first "/". The lone
// exception is the global "oauth.change" signal (target "oauth"): it carries no
// namespace-private data and its WebUI consumers are global-admin-gated, so it is
// delivered to every connection unfiltered rather than being scoped against a
// pseudo-namespace no real grant matches.
func notifyEventNamespace(e notify.Event) (namespace string, scoped bool) {
	if e.Kind == "oauth.change" {
		return "", false
	}
	ns, _, _ := strings.Cut(e.Target, "/")
	return ns, true
}

func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := m.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("upgrade error: %v", err)
		return
	}
	defer conn.Close()
	// NewClient captures the WebUI session principal (B-28 stage 1) from the upgrade
	// request context (attached by authapi.Middleware) so web writes are authored as
	// the logged-in user and the gate can read the connection's scope.
	client := uiws.NewClient(conn, fmt.Sprintf("ws-%d", m.connSeq.Add(1)), r)

	// Subscribe to the notification center and forward events to this browser as
	// NOTIFY messages. The callback is non-blocking: it pushes onto a bounded
	// buffer and drops on full so a slow client cannot stall the publisher
	// (directive §4.2 / §5.3). A nil center yields a no-op subscription.
	//
	// SubscribeAs ties the subscription to this connection's sender id so the
	// center excludes this connection from events it originated (2026-06-01
	// sender-exclusion directive): a write made on this connection is not echoed
	// back to it as if a second actor had made it.
	events := make(chan notify.Event, notify.ChanBuffer)
	if m.holdBeforeSubscribe != nil {
		m.holdBeforeSubscribe()
	}
	unsubscribe := m.notify.SubscribeAs(client.ID, func(e notify.Event) {
		// Delivery-time authorization filter: a connection must not receive a
		// NOTIFY for a namespace its session scope cannot read — an unsolicited
		// push must not reveal activity (target/path existence) that a matching
		// read request would refuse. This is the same Client.CanRead check the
		// request gate and pkg/uiws.Hub apply (the D6 promotion); it is applied
		// HERE, in the subscribe callback before the bounded buffer, so a
		// filtered-out event never occupies a slot meant for one the client can
		// see. Sender-exclusion (upstream, in the Center's dispatch) and the
		// select/default backpressure below are unchanged — this is purely an
		// added read check on delivery.
		if ns, scoped := notifyEventNamespace(e); scoped && !client.CanRead(ns) {
			return
		}
		select {
		case events <- e:
		default:
			m.notifyDrops.Add(1)
			log.Printf("notify subscriber buffer full, dropping event kind=%s target=%s path=%s",
				e.Kind, e.Target, e.Path)
		}
	})

	drainDone := make(chan struct{})
	// pass: held by TestHub_AClientJoinsWhileAnotherHasStoppedReading
	go func() {
		defer close(drainDone)
		for e := range events {
			if err := client.WriteMessage(MsgNotify, e); err != nil {
				return // write failure: the connection is going away
			}
		}
	}()

	// Read loop: request/response, unchanged in behaviour.
	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			break
		}

		var wsMsg uiws.WSMessage
		if err := json.Unmarshal(message, &wsMsg); err != nil {
			client.SendError("Invalid message format")
			continue
		}

		// The single /ws/ui authorization gate (B-28 stage-2 flip): every message is
		// checked here, before its handler, through the shared authz.Authorize — not
		// scattered into the handlers. A refusal sends PERMISSION_DENIED and skips the
		// handler.
		if !client.Gate(wsMsg.Type, wsMsg.Payload, m.levels, m.superOps) {
			continue
		}

		// Core ops (ACCOUNT_*/ADMIN_*/OAUTH_*/DOMAIN_*/CLIENT_*) are owned by the
		// embedded CoreHandlers; Dispatch returns true when it handled the message.
		// Everything else is a document op handled by the switch below.
		if m.Dispatch(client, wsMsg.Type, wsMsg.Payload) {
			continue
		}

		switch wsMsg.Type {
		case ScopeAnalyze:
			m.handleScopeAnalyze(client, wsMsg.Payload)
		case ScopeComplete:
			m.handleScopeComplete(client, wsMsg.Payload)
		case GetProjects:
			m.handleGetProjects(client, wsMsg.Payload)
		case GetTree:
			m.handleGetTree(client, wsMsg.Payload)
		case ReadFile:
			m.handleReadFile(client, wsMsg.Payload)
		case WriteDraft:
			m.handleWriteDraft(client, wsMsg.Payload)
		case SaveFile:
			m.handleSaveFile(client, wsMsg.Payload)
		case MsgCreateProject:
			m.handleCreateProject(client, wsMsg.Payload)
		case MsgDeleteProject:
			m.handleDeleteProject(client, wsMsg.Payload)
		case MsgCreateNamespace:
			m.handleCreateNamespace(client, wsMsg.Payload)
		case MsgDeleteNamespace:
			m.handleDeleteNamespace(client, wsMsg.Payload)
		case MsgNamespaceHealth:
			m.handleNamespaceHealth(client)
		case MsgNamespaceRecover:
			m.handleNamespaceRecover(client, wsMsg.Payload)
		case MsgMoveProject:
			m.handleMoveProject(client, wsMsg.Payload)
		case MsgRenameProject:
			m.handleRenameProject(client, wsMsg.Payload)
		case MsgRenameNamespace:
			m.handleRenameNamespace(client, wsMsg.Payload)
		case MsgSearchFiles:
			m.handleSearchFiles(client, wsMsg.Payload)
		case MsgGetHistory:
			m.handleGetHistory(client, wsMsg.Payload)
		case MsgGetFileAt:
			m.handleGetFileAt(client, wsMsg.Payload)
		case MsgGetDiff:
			m.handleGetDiff(client, wsMsg.Payload)
		case MsgMoveFile:
			m.handleMoveFile(client, wsMsg.Payload)
		case MsgDeleteFile:
			m.handleDeleteFile(client, wsMsg.Payload)
		case MsgRecoverProject:
			m.handleRecoverProject(client, wsMsg.Payload)
		case MsgListDeleted:
			m.handleListDeleted(client, wsMsg.Payload)
		case MsgReviveFile:
			m.handleReviveFile(client, wsMsg.Payload)
		case MsgLibrarianStatus:
			m.handleLibrarianStatus(client)
		case MsgRefreshLibrarianStatus:
			m.handleRefreshLibrarianStatus(client)
		case MsgReloadLibrarianConfig:
			m.handleReloadLibrarianConfig(client)
		case MsgServerNetworkInfo:
			m.handleServerNetworkInfo(client)
		default:
			client.SendError("Unknown message type")
		}
	}

	// Connection is closing. Unsubscribe first so no further callback runs (the
	// unsubscribe returns only after any in-flight fan-out completes), then close
	// the channel so the drain goroutine exits. Ordering avoids send-on-closed.
	unsubscribe()
	close(events)
	// waits: own, this connection's forwarding goroutine.
	<-drainDone
}

// ProjectInfo is one project entry in the GET_PROJECTS response: its namespace,
// name, and health state (healthy | corrupted | dangerous) for the status badge.
// The namespace lets the Web UI group and filter across namespaces (B-13 / B-22).
type ProjectInfo struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	State     string `json:"state"`
}

// projectStateReader is the optional capability the storage layer provides for
// per-project health; type-asserted so the UI need not widen StorageService.
type projectStateReader interface {
	State(namespace, projectName string) storage.ProjectState
}

// projectRecoverer is the optional storage capability behind RECOVER_PROJECT:
// re-sync the write-path baseline to the on-disk git HEAD and return the resulting
// state. Type-asserted (like projectStateReader) so StorageService stays unwidened.
type projectRecoverer interface {
	ResyncToHead(namespace, projectName string) (storage.ProjectState, error)
}

// projectDeleter / namespaceManager are the optional storage capabilities behind the
// B-28 ns/proj-management destructive ops, type-asserted (like projectRecoverer) so
// StorageService stays unwidened.
type projectDeleter interface {
	DeleteProjectOutcome(ctx context.Context, namespace, projectName string) (uncommitted int, err error)
}

type namespaceManager interface {
	CreateNamespace(namespace string) (created bool, err error)
	DeleteNamespace(ctx context.Context, namespace string) error
}

// projectMover is the optional storage capability behind MOVE_PROJECT (B-28 project move).
type projectMover interface {
	MoveProject(ctx context.Context, oldNamespace, projectName, newNamespace string) error
}

// projectRenamer / namespaceRenamer are the optional storage capabilities behind
// RENAME_PROJECT / RENAME_NAMESPACE (B-28 ns/proj rename).
type projectRenamer interface {
	RenameProject(ctx context.Context, namespace, oldName, newName string) error
}

type namespaceRenamer interface {
	RenameNamespace(ctx context.Context, oldName, newName string) error
}

// namespaceHealthReader / namespaceRecoverer are the optional storage capabilities behind
// the B-28 stage-B health + recovery ops, type-asserted like the others.
type namespaceHealthReader interface {
	CheckAllHealth() storage.HealthReport
}

type namespaceRecoverer interface {
	DropMissingNamespace(namespace string) (dropped bool, uncommitted int, err error)
	DropMissingProject(namespace, projectName string) (dropped bool, uncommitted int, err error)
	CleanOrphanedSibling(namespace, name string) (cleaned bool, err error)
	AdoptForeign(namespace, projectName string) (adopted []string, err error)
}

// handleGetProjects returns one entry per project across every namespace, each
// carrying its namespace, name, and health state. The payload's namespace field
// is ignored: the Web UI receives the full set and filters client-side (B-13 /
// B-22). The state badge and recovery dialog (storage redesign) read the same
// state field, unchanged.
func (m *Manager) handleGetProjects(client *uiws.Client, payload json.RawMessage) {
	namespaces, err := m.storage.ListNamespaces()
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to list namespaces: %v", err))
		return
	}

	sr, _ := m.storage.(projectStateReader)
	infos := make([]ProjectInfo, 0)
	for _, ns := range namespaces {
		projects, err := m.storage.ListProjects(ns)
		if err != nil {
			client.SendError(fmt.Sprintf("Failed to list projects: %v", err))
			return
		}
		// Global-read filter (B-28 stage 3, the deferred stage-2 item): a logged-in
		// scoped user sees only the namespaces it has at least read on; a super-user
		// (or the no-principal no-lockout connection) sees all. Result-shaping after
		// the gate already authorized the global read.
		if !client.CanRead(ns) {
			continue
		}
		for _, name := range projects {
			state := string(storage.StateHealthy)
			if sr != nil {
				state = string(sr.State(ns, name))
			}
			infos = append(infos, ProjectInfo{Namespace: ns, Name: name, State: state})
		}
	}
	client.SendResponse(GetProjects, infos)
}

func (m *Manager) handleCreateProject(client *uiws.Client, payload json.RawMessage) {
	var p CreateProjectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for CREATE_PROJECT")
		return
	}

	// Sender identity: this connection originated the create, so the resulting
	// project.create NOTIFY must not be echoed back to it (2026-06-01 directive).
	ctx := notify.WithSender(context.Background(), client.ID)
	if _, err := m.storage.CreateProjectCtx(ctx, p.Namespace, p.ProjectName); err != nil {
		client.SendError(fmt.Sprintf("Failed to create project: %v", err))
		return
	}

	client.SendResponse(MsgCreateProject, map[string]string{
		"status": "ok",
	})
}

// NamespacePayload carries just a namespace name (CREATE_NAMESPACE / DELETE_NAMESPACE).
type NamespacePayload struct {
	Namespace string `json:"namespace"`
}

func (m *Manager) handleDeleteProject(client *uiws.Client, payload json.RawMessage) {
	var p CreateProjectPayload // {namespace, projectName} — same shape as create
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for DELETE_PROJECT")
		return
	}
	pd, ok := m.storage.(projectDeleter)
	if !ok {
		client.SendError("project deletion is not available on this server")
		return
	}
	ctx := notify.WithSender(context.Background(), client.ID)
	uncommitted, err := pd.DeleteProjectOutcome(ctx, p.Namespace, p.ProjectName)
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to delete project: %v", err))
		return
	}
	client.SendResponse(MsgDeleteProject, removedResponse(uncommitted))
}

func (m *Manager) handleCreateNamespace(client *uiws.Client, payload json.RawMessage) {
	var p NamespacePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for CREATE_NAMESPACE")
		return
	}
	nm, ok := m.storage.(namespaceManager)
	if !ok {
		client.SendError("namespace management is not available on this server")
		return
	}
	if _, err := nm.CreateNamespace(p.Namespace); err != nil {
		client.SendError(fmt.Sprintf("Failed to create namespace: %v", err))
		return
	}
	client.SendResponse(MsgCreateNamespace, map[string]string{"status": "ok"})
}

func (m *Manager) handleDeleteNamespace(client *uiws.Client, payload json.RawMessage) {
	var p NamespacePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for DELETE_NAMESPACE")
		return
	}
	nm, ok := m.storage.(namespaceManager)
	if !ok {
		client.SendError("namespace management is not available on this server")
		return
	}
	ctx := notify.WithSender(context.Background(), client.ID)
	if err := nm.DeleteNamespace(ctx, p.Namespace); err != nil {
		client.SendError(fmt.Sprintf("Failed to delete namespace: %v", err))
		return
	}
	client.SendResponse(MsgDeleteNamespace, map[string]string{"status": "ok"})
}

// MoveProjectPayload is the /ws/ui project-move request (B-28). namespace is the SOURCE;
// newNamespace the TARGET (must pre-exist). super-user-gated (wsSuperUserOps).
type MoveProjectPayload struct {
	Namespace    string `json:"namespace"`
	ProjectName  string `json:"projectName"`
	NewNamespace string `json:"newNamespace"`
}

func (m *Manager) handleMoveProject(client *uiws.Client, payload json.RawMessage) {
	var p MoveProjectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for MOVE_PROJECT")
		return
	}
	mv, ok := m.storage.(projectMover)
	if !ok {
		client.SendError("project move is not available on this server")
		return
	}
	ctx := notify.WithSender(context.Background(), client.ID)
	if err := mv.MoveProject(ctx, p.Namespace, p.ProjectName, p.NewNamespace); err != nil {
		client.SendError(fmt.Sprintf("Failed to move project: %v", err))
		return
	}
	client.SendResponse(MsgMoveProject, map[string]string{"status": "ok"})
}

// RenameProjectPayload is the /ws/ui project-rename request (B-28). namespace + projectName
// identify the project; newProjectName is the new name (must be free in the namespace).
// admin-on-namespace-gated (wsLevels). Keys match wsTarget (namespace/projectName).
type RenameProjectPayload struct {
	Namespace      string `json:"namespace"`
	ProjectName    string `json:"projectName"`
	NewProjectName string `json:"newProjectName"`
}

func (m *Manager) handleRenameProject(client *uiws.Client, payload json.RawMessage) {
	var p RenameProjectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for RENAME_PROJECT")
		return
	}
	rn, ok := m.storage.(projectRenamer)
	if !ok {
		client.SendError("project rename is not available on this server")
		return
	}
	ctx := notify.WithSender(context.Background(), client.ID)
	if err := rn.RenameProject(ctx, p.Namespace, p.ProjectName, p.NewProjectName); err != nil {
		client.SendError(fmt.Sprintf("Failed to rename project: %v", err))
		return
	}
	client.SendResponse(MsgRenameProject, map[string]string{"status": "ok"})
}

// RenameNamespacePayload is the /ws/ui namespace-rename request (B-28). namespace is the
// current name; newNamespace the new name. super-user-gated (wsSuperUserOps).
type RenameNamespacePayload struct {
	Namespace    string `json:"namespace"`
	NewNamespace string `json:"newNamespace"`
}

func (m *Manager) handleRenameNamespace(client *uiws.Client, payload json.RawMessage) {
	var p RenameNamespacePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for RENAME_NAMESPACE")
		return
	}
	rn, ok := m.storage.(namespaceRenamer)
	if !ok {
		client.SendError("namespace rename is not available on this server")
		return
	}
	ctx := notify.WithSender(context.Background(), client.ID)
	if err := rn.RenameNamespace(ctx, p.Namespace, p.NewNamespace); err != nil {
		client.SendError(fmt.Sprintf("Failed to rename namespace: %v", err))
		return
	}
	client.SendResponse(MsgRenameNamespace, map[string]string{"status": "ok"})
}

// NamespaceRecoverPayload is the /ws/ui recovery request. ProjectName empty ⇒ a
// whole-namespace action (super-user only). Keys match wsTarget (namespace/projectName).
type NamespaceRecoverPayload struct {
	Action      string `json:"action"`
	Namespace   string `json:"namespace"`
	ProjectName string `json:"projectName"`
}

func (m *Manager) handleNamespaceHealth(client *uiws.Client) {
	hr, ok := m.storage.(namespaceHealthReader)
	if !ok {
		client.SendError("namespace health is not available on this server")
		return
	}
	// The gate authorized admin-somewhere; filter the picture to the principal's admin
	// namespaces (a super-user sees all, incl. base-level foreign namespaces).
	client.SendResponse(MsgNamespaceHealth, filterHealthByAdminScope(hr.CheckAllHealth(), client.Scope()))
}

// Librarian is what the UI asks about the librarian's configuration. It is satisfied by
// internal/libconfig.Owner, which holds that configuration and applies it; the manager
// neither derives one nor decides anything about it.
//
// Every method answers with a whole snapshot - the configuration in force, the last
// observation of each role and the embedding role's live state - because the card is one thing.
type Librarian interface {
	// Status is the cached view: no call is originated.
	Status() libstatus.Snapshot
	// RefreshStatus re-probes the embedding and ranking roles - one real (tiny) call each,
	// never the API key.
	RefreshStatus(context.Context) libstatus.Snapshot
	// Reload re-reads the config FILE and installs it.
	Reload(context.Context) libstatus.Snapshot
}

// SetLibrarian wires the librarian's configuration owner. Called once at startup from
// cmd/shoka. Leaving it unset leaves every librarian answer "unconfigured".
func (m *Manager) SetLibrarian(l Librarian) { m.librarian = l }

// unwiredLibrarian answers for a server that has no librarian at all — the manager is
// embedded by programs that do not build one. It is a stand-in rather than a nil check at
// each handler: the handlers then have no branch on the librarian's presence, which is
// what made four of them able to disagree.
type unwiredLibrarian struct{}

func (unwiredLibrarian) unconfigured() libstatus.Snapshot {
	return libstatus.Snapshot{
		Detail: "the librarian was not configured at startup; set librarian.enabled and restart to enable it",
	}
}

func (u unwiredLibrarian) Status() libstatus.Snapshot                       { return u.unconfigured() }
func (u unwiredLibrarian) RefreshStatus(context.Context) libstatus.Snapshot { return u.unconfigured() }
func (u unwiredLibrarian) Reload(context.Context) libstatus.Snapshot        { return u.unconfigured() }

// lib is the ONE place the manager asks whether it has a librarian.
func (m *Manager) lib() Librarian {
	if m.librarian == nil {
		return unwiredLibrarian{}
	}
	return m.librarian
}

// SetNetworkInfoProvider wires the server network endpoint provider. Called once
// at startup from cmd/shoka with a closure that returns the server's listener
// entries. Consumers (GitYard) supply their own provider that includes SSH/git entries.
func (m *Manager) SetNetworkInfoProvider(f func() []NetworkElement) {
	m.networkInfoProvider = f
}

func (m *Manager) handleServerNetworkInfo(client *uiws.Client) {
	var elements []NetworkElement
	if m.networkInfoProvider != nil {
		elements = m.networkInfoProvider()
	}
	if elements == nil {
		elements = []NetworkElement{}
	}
	client.SendResponse(MsgServerNetworkInfo, struct {
		Elements []NetworkElement `json:"elements"`
	}{Elements: elements})
}

// librarianCall is the shape of the librarian handlers: ask the owner, send what it
// answers. The 30-second bound is the UI's, not the owner's — a websocket handler must not
// wait forever on a backend, and the owner's own request timeout is the configuration's.
//
// DERIVED from what is on the other end of the websocket: a person watching a status panel.
// The ask behind it is a status snapshot, not a generation — the owner answers it from state
// it already holds, and the slowest HTTP round trip ever measured against a live Shoka
// server on this machine is 35.363ms (2026-09-11, 51 trips). Thirty seconds is 848 times
// that, so it can only be reached by a backend that has stopped, and it is deliberately
// well under the librarian's own 90-second request ceiling (internal/config's
// defaultLibrarianRequestTimeout): a browser panel that has shown a spinner for half a
// minute has already told the operator what it needs to, and waiting out the full
// generation ceiling would tell them nothing more.
func (m *Manager) librarianCall(client *uiws.Client, ask func(context.Context) libstatus.Snapshot) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client.SendResponse(MsgLibrarianStatus, ask(ctx))
}

// handleReloadLibrarianConfig re-reads the config file and installs it (super-user only).
// One real (tiny) API call per invocation — never the API key. What a failed connection
// test leaves in force is the owner's decision, and the snapshot says which it took.
func (m *Manager) handleReloadLibrarianConfig(client *uiws.Client) {
	m.librarianCall(client, m.lib().Reload)
}

// handleLibrarianStatus returns the cached librarian health snapshot — a cheap
// read, NOT a fresh API call (the WebUI shows the last cached result on load).
func (m *Manager) handleLibrarianStatus(client *uiws.Client) {
	client.SendResponse(MsgLibrarianStatus, m.lib().Status())
}

// handleRefreshLibrarianStatus re-runs the one-call health-check on demand (the
// operator's manual refresh) and returns the fresh snapshot. One real (tiny) API
// call per click — never the API key.
func (m *Manager) handleRefreshLibrarianStatus(client *uiws.Client) {
	m.librarianCall(client, m.lib().RefreshStatus)
}

// filterHealthByAdminScope narrows a health report to what the principal may see: a
// super-user keeps everything; a namespace-admin keeps only the namespaces it administers
// and the base-level foreign-namespace listing is dropped (super-user-only view).
func filterHealthByAdminScope(report storage.HealthReport, scope string) storage.HealthReport {
	adminNs, superUser := authz.AdminNamespaces(scope)
	if superUser {
		return report
	}
	allow := make(map[string]bool, len(adminNs))
	for _, ns := range adminNs {
		allow[ns] = true
	}
	out := storage.HealthReport{}
	for _, nh := range report.Namespaces {
		if allow[nh.Name] {
			out.Namespaces = append(out.Namespaces, nh)
		}
	}
	return out
}

func (m *Manager) handleNamespaceRecover(client *uiws.Client, payload json.RawMessage) {
	var p NamespaceRecoverPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for NAMESPACE_RECOVER")
		return
	}
	nr, ok := m.storage.(namespaceRecoverer)
	if !ok {
		client.SendError("namespace recovery is not available on this server")
		return
	}
	if p.Namespace == "" {
		p.Namespace = "default"
	}
	nsLevel := p.ProjectName == "" // a whole-namespace action

	// Whole-namespace actions are super-user only: the dispatch gate authorized only
	// admin-on-the-namespace (which a namespace-admin satisfies for its own namespace), so
	// tighten here — mirroring the MCP handler / the create/delete-namespace ops.
	denyNamespaceLevel := func() bool {
		if nsLevel && !authz.IsSuperUser(client.Scope()) {
			client.SendResponse(uiws.MsgPermissionDenied, uiws.PermissionDeniedPayload{
				Op:       string(MsgNamespaceRecover),
				Required: "super-user",
				Message:  "permission denied: a whole-namespace recovery action requires a super-user",
			})
			return true
		}
		return false
	}

	var err error
	uncommitted := 0
	switch p.Action {
	case "drop_missing":
		if denyNamespaceLevel() {
			return
		}
		if nsLevel {
			_, uncommitted, err = nr.DropMissingNamespace(p.Namespace)
		} else {
			_, uncommitted, err = nr.DropMissingProject(p.Namespace, p.ProjectName)
		}
	case "clean_orphaned":
		if nsLevel {
			client.SendError("clean_orphaned requires projectName (the stray's base name)")
			return
		}
		_, err = nr.CleanOrphanedSibling(p.Namespace, p.ProjectName)
	case "adopt":
		if denyNamespaceLevel() {
			return
		}
		_, err = nr.AdoptForeign(p.Namespace, p.ProjectName)
	default:
		client.SendError("invalid action: must be drop_missing | clean_orphaned | adopt")
		return
	}
	if err != nil {
		client.SendError(fmt.Sprintf("namespace recovery failed: %v", err))
		return
	}
	client.SendResponse(MsgNamespaceRecover, removedResponse(uncommitted))
}

func (m *Manager) handleGetTree(client *uiws.Client, payload json.RawMessage) {
	var p GetTreePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for GET_TREE")
		return
	}

	tree, err := m.getTree(p.Namespace, p.ProjectName, "")
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to get tree: %v", err))
		return
	}

	client.SendResponse(GetTree, tree)
}

func (m *Manager) getTree(namespace, projectName, path string) ([]FileNode, error) {
	files, modTimes, err := m.storage.ListFiles(namespace, projectName, path)
	if err != nil {
		return nil, err
	}

	var nodes []FileNode
	for _, f := range files {
		isDir := strings.HasSuffix(f, "/")
		name := strings.TrimSuffix(f, "/")
		nodePath := filepath.Join(path, name)

		node := FileNode{
			Name:  name,
			Path:  nodePath,
			IsDir: isDir,
		}

		if t, ok := modTimes[f]; ok {
			node.ModifiedAt = t.UTC().Format(time.RFC3339)
		}

		if isDir {
			children, err := m.getTree(namespace, projectName, nodePath)
			if err != nil {
				return nil, err
			}
			node.Children = children
		}

		nodes = append(nodes, node)
	}

	return nodes, nil
}

func (m *Manager) handleReadFile(client *uiws.Client, payload json.RawMessage) {
	var p ReadFilePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for READ_FILE")
		return
	}

	content, etag, err := m.storage.ReadFileWithETag(p.Namespace, p.ProjectName, p.Path)
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to read file: %v", err))
		return
	}

	// etag travels with the content so the client can send it back as if_match on
	// a subsequent SAVE_FILE. Clients that ignore the field are unaffected.
	client.SendResponse(ReadFile, map[string]string{
		"path":    p.Path,
		"content": content,
		"etag":    etag,
	})
}

// handleSearchFiles runs a project-scoped search via the shared
// storage.SearchFiles capability and returns the matches. It is read-only — no
// commit, no NOTIFY — so, like handleReadFile, it carries no identity or sender
// context. A nil result is normalised to an empty slice so the wire shape is
// always {"matches": [...]}.
func (m *Manager) handleSearchFiles(client *uiws.Client, payload json.RawMessage) {
	var p SearchFilesPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for SEARCH_FILES")
		return
	}

	// The request's own strings go to the door, which is where a request becomes a
	// question: the phrase, the side of the document and the range are all validated
	// by search.Ask, in one place, rather than half here and half there.
	res, err := m.storage.SearchFiles(p.Namespace, p.ProjectName, p.Query, p.SearchIn, p.From, p.To)
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to search files: %v", err))
		return
	}
	// This frame is mode:"exact", so it carries what exact mode has always carried:
	// storage.ExactRows is where the provenance the derivation attached is dropped,
	// and it is also what makes the wire shape a list rather than a null.
	matches := storage.ExactRows(res.Matches)

	client.SendResponse(MsgSearchResult, SearchResultPayload{Matches: matches, Truncated: res.Truncated, Spread: res.Spread})
}

// handleMoveFile renames/moves a file via storage.Move. Like SAVE_FILE it is the
// operator acting as themselves (identity.WithUser → operator is the commit
// Author) and carries the connection's sender id so the resulting file.move
// NOTIFY is not echoed back to this connection. A conflict (stale if_match, or an
// existing target with no if_match) returns the same CONFLICT frame SAVE_FILE
// uses; success returns MOVE_ACK with the new etag and an always-0
// links_rewritten count (a move is a pure path change; inbound-link rewriting is
// disabled and the rewriter retained dormant per B-33).
func (m *Manager) handleMoveFile(client *uiws.Client, payload json.RawMessage) {
	var p MoveFilePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for MOVE_FILE")
		return
	}

	ctx := identity.WithUser(context.Background(), userIdentity(client))
	ctx = notify.WithSender(ctx, client.ID)

	var ifMatch *string
	if p.IfMatch != "" {
		ifMatch = &p.IfMatch
	}

	newEtag, links, err := m.storage.Move(ctx, "", p.Namespace, p.ProjectName, p.SourcePath, p.TargetPath, ifMatch)
	if err != nil {
		var conflict *storage.VersionConflictError
		if errors.As(err, &conflict) {
			client.SendResponse(MsgConflict, ConflictPayload{
				Path:        p.TargetPath,
				CurrentETag: conflict.Current,
				Message:     "Move rejected: the file was modified or the target already exists",
			})
			return
		}
		client.SendError(fmt.Sprintf("Failed to move file: %v", err))
		return
	}

	client.SendResponse(MsgMoveAck, MoveAckPayload{
		SourcePath:     p.SourcePath,
		TargetPath:     p.TargetPath,
		NewETag:        newEtag,
		LinksRewritten: links,
	})
}

// handleDeleteFile removes a file via the existing storage.Delete, mirroring
// handleMoveFile: like SAVE_FILE/MOVE_FILE it is the operator acting as themselves
// (identity.WithUser → operator is the commit Author) and carries the connection's
// sender id so the resulting file.delete NOTIFY is not echoed back to this
// connection. A stale if_match returns the SAME CONFLICT frame SAVE_FILE/MOVE_FILE
// use (the file changed during the client-side grace), so a mid-grace edit is
// surfaced rather than silently destroyed; success returns DELETE_ACK with the
// deleted path. No storage or tool change — the delete is git-tracked and
// recoverable via History.
func (m *Manager) handleDeleteFile(client *uiws.Client, payload json.RawMessage) {
	var p DeleteFilePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for DELETE_FILE")
		return
	}

	ctx := identity.WithUser(context.Background(), userIdentity(client))
	ctx = notify.WithSender(ctx, client.ID)

	var ifMatch *string
	if p.IfMatch != "" {
		ifMatch = &p.IfMatch
	}

	if err := m.storage.Delete(ctx, "", p.Namespace, p.ProjectName, p.Path, ifMatch); err != nil {
		var conflict *storage.VersionConflictError
		if errors.As(err, &conflict) {
			client.SendResponse(MsgConflict, ConflictPayload{
				Path:        p.Path,
				CurrentETag: conflict.Current,
				Message:     "Delete rejected: the file was modified after it was queued",
			})
			return
		}
		client.SendError(fmt.Sprintf("Failed to delete file: %v", err))
		return
	}

	client.SendResponse(MsgDeleteAck, DeleteAckPayload{Path: p.Path})
}

// handleRecoverProject re-syncs a project's write-path baseline to the actual
// on-disk git HEAD (storage.ResyncToHead) and reports the resulting state. It is the
// Web UI half of the stale-HEAD recovery: a clean-on-disk project stranded in a
// false `corrupted` is restored to healthy and writes re-enable; a project with
// genuine uncommitted drift stays corrupted and the ack says so. Non-destructive —
// no commit, no discard.
func (m *Manager) handleRecoverProject(client *uiws.Client, payload json.RawMessage) {
	var p RecoverProjectPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for RECOVER_PROJECT")
		return
	}
	if p.ProjectName == "" {
		client.SendError("RECOVER_PROJECT requires projectName")
		return
	}

	rec, ok := m.storage.(projectRecoverer)
	if !ok {
		client.SendError("Recovery is not supported by this server")
		return
	}
	state, err := rec.ResyncToHead(p.Namespace, p.ProjectName)
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to recover project: %v", err))
		return
	}

	ack := RecoverAckPayload{
		Namespace: p.Namespace,
		Project:   p.ProjectName,
		State:     string(state),
		Recovered: state == storage.StateHealthy,
	}
	switch state {
	case storage.StateHealthy:
		ack.Message = "Re-synced to the on-disk HEAD; the project is healthy and writes are enabled."
	case storage.StateCorrupted:
		ack.Message = "The working tree has genuine uncommitted drift, so the project stays corrupted. Use the recover dialog's accept-working-tree (adopt) or accept-head (discard) to resolve it."
	case storage.StateDangerous:
		ack.Message = "The project's .git is unreadable or absent (dangerous); it cannot be recovered from here."
	default:
		ack.Message = fmt.Sprintf("Project state: %s.", state)
	}
	client.SendResponse(MsgRecoverAck, ack)
}

// The OAuth/domain/confidential handlers (OAUTH_*/DOMAIN_*/CLIENT_*) live on the
// embedded *CoreHandlers in core_oauth.go (the 2026-06-21 extraction) and are
// promoted onto *Manager, so the dispatch switch reaches them unchanged.

func (m *Manager) handleWriteDraft(client *uiws.Client, payload json.RawMessage) {
	var p WriteDraftPayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for WRITE_DRAFT")
		return
	}

	draftPath, err := m.drafts.GetDraftPath(p.Namespace, p.ProjectName, p.Path)
	if err != nil {
		client.SendError(fmt.Sprintf("Failed to get draft path: %v", err))
		return
	}

	if err := m.drafts.SaveDraft(draftPath, []byte(p.Content)); err != nil {
		client.SendError(fmt.Sprintf("Failed to save draft: %v", err))
		return
	}

	client.SendResponse(WriteDraft, map[string]string{
		"status": "ok",
	})
}

func (m *Manager) handleSaveFile(client *uiws.Client, payload json.RawMessage) {
	var p SaveFilePayload
	if err := json.Unmarshal(payload, &p); err != nil {
		client.SendError("Invalid payload for SAVE_FILE")
		return
	}

	// A web save is the operator acting as themselves, not an agent: attribute the
	// commit's Author to the configured operator user (identity.WithUser). The
	// empty User keeps single-user mode; a future authenticated request substitutes
	// the actual user at this call site. The ctx-aware Write carries the identity
	// (the old WriteFile path used context.Background() and resolved to the default
	// agent).
	ctx := identity.WithUser(context.Background(), userIdentity(client))
	// Sender identity: this connection originated the write, so the resulting
	// file.write NOTIFY must not be echoed back to it (2026-06-01 directive).
	ctx = notify.WithSender(ctx, client.ID)

	// Resolve Content per content_encoding through the SAME shared helper the MCP
	// write_file tool uses (no duplicate allowlist): empty/"utf8" is literal text
	// (the existing editor/create behaviour); "base64" decodes byte-faithfully and
	// enforces the closed markdown/json/yaml allowlist. This is the external file
	// drag-and-drop ADD path (B-28). A rejection (disallowed format / malformed
	// base64) is surfaced as an ERROR frame and nothing is written.
	content, msg, _, ok := ingest.DecodeContent(p.Path, p.Content, p.ContentEncoding)
	if !ok {
		client.SendError(msg)
		return
	}

	// if_match present → optimistic concurrency; absent → unchecked write (nil),
	// preserving the pre-versioning behaviour for callers that have not adopted it.
	var ifMatch *string
	if p.IfMatch != "" {
		ifMatch = &p.IfMatch
	}

	// The no-silent-overwrite guard is scoped to the base64 path so the existing utf8
	// create/editor flow is unchanged; the rest is saveIngested, which the shoka-cli
	// upload route (upload.go) shares.
	out := m.saveIngested(ctx, p.Namespace, p.ProjectName, p.Path, content, ifMatch, p.ContentEncoding == "base64" && ifMatch == nil)
	if out.conflict != nil {
		client.SendResponse(MsgConflict, *out.conflict)
		return
	}
	if out.err != nil {
		client.SendError(fmt.Sprintf("Failed to save file: %v", out.err))
		return
	}
	etag := out.etag

	// Return the new etag so the client can use it as if_match for its next save
	// (the editor's read-modify-write loop).
	client.SendResponse(SaveAck, map[string]string{
		"path":   p.Path,
		"status": "ok",
		"etag":   etag,
	})
}

// saveOutcome is what saveIngested did: it wrote and carries the new etag, or it
// refused with a conflict, or it failed.
type saveOutcome struct {
	etag     string
	conflict *ConflictPayload
	err      error
}

// saveIngested is the write behind every ingest front door of the Web UI's: the
// /ws/ui SAVE_FILE handler and the shoka-cli upload route (ServeUpload) both end here, so
// the two cannot differ in what they refuse or in the commit they make.
//
// No-silent-overwrite (B-28, operator decision ②): with refuseExisting set, a file landing
// on an existing name is REFUSED rather than clobbered — mirroring move_file's policy
// (storage.Move: a target that exists with no ifMatch is refused). The check is
// server-authoritative (a client cannot bypass it); the etag carried back lets the client
// confirm-then-overwrite by resending it as if_match.
func (m *Manager) saveIngested(ctx context.Context, namespace, project, path, content string, ifMatch *string, refuseExisting bool) saveOutcome {
	var etag string
	var err error
	if refuseExisting {
		// That there is no file is decided under the lock it is written under.
		etag, err = m.storage.Create(ctx, "", namespace, project, path, content)
	} else {
		etag, err = m.storage.Write(ctx, "", namespace, project, path, content, ifMatch)
	}
	if err != nil {
		var conflict *storage.VersionConflictError
		if errors.As(err, &conflict) {
			message := "File was modified by someone else"
			if refuseExisting {
				message = "A file already exists at this path; confirm to overwrite it"
			}
			return saveOutcome{conflict: &ConflictPayload{
				Path:        path,
				CurrentETag: conflict.Current,
				Message:     message,
			}}
		}
		return saveOutcome{err: err}
	}
	return saveOutcome{etag: etag}
}

// removedResponse acknowledges a removal, saying how many answered changes that had never been
// committed went with it, into lost+found.
func removedResponse(uncommitted int) map[string]any {
	r := map[string]any{"status": "ok"}
	if uncommitted > 0 {
		r["uncommitted"] = uncommitted
	}
	return r
}
