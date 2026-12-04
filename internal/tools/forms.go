package tools

// The text forms of the MCP results (docs/contracts/mcp-v1.md, "Result forms").
//
// Every tool returns TEXT ONLY: no outputSchema, no structuredContent. A handler still builds its
// typed Out value (the handlers and their tests are about what the tool decided); TextOnly turns
// that value into the one text block an agent reads, with the renderer written for the tool.
//
// The rules, written once:
//
//  1. Plain text, no wrapper object.
//  2. A list is one item per line. An empty list prints one word only where silence would be
//     ambiguous (search: "no matches").
//  3. A row is its fields on one line, space-separated, in a fixed order stated in the tool's
//     description. Free text goes last, or on following lines indented two spaces.
//  4. A label is kept where a bare value is ambiguous (etag, size, modified, heading).
//  5. An empty or default field is not printed. The contract says what each absence means.
//  6. A document body is printed raw after a header ended by a blank line, with nothing after it.
//  7. Timestamps are UTC to the second, except a commit's own date, which keeps its offset.
//  8. Numbers keep the precision a reader uses: similarity 2 decimals, BM25 1.
//  9. An error is one line, with no server filesystem path, saying what was wrong and what to do.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/opmeta"
)

// Scrubber turns the text of an error into the text the caller sees.
type Scrubber func(string) string

// TextOnly adapts a typed handler to the text-only form. The SDK sends no output schema and no
// structured content for an Out of `any`; the result is the one text block render produces. A
// result the handler built itself (every refusal: IsError) is passed through with its text
// scrubbed, and so is a Go error, which the SDK would otherwise wrap unscrubbed.
func TextOnly[In, Out any](scrub Scrubber, h func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error), render func(In, Out) string) mcp.ToolHandlerFor[In, any] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		res, out, err := h(ctx, req, in)
		if err != nil {
			if _, wire := err.(*jsonrpc.Error); wire {
				return nil, nil, err
			}
			return errorResult(scrub(err.Error())), nil, nil
		}
		if res != nil {
			for _, c := range res.Content {
				if t, ok := c.(*mcp.TextContent); ok {
					t.Text = scrub(t.Text)
				}
			}
			return res, nil, nil
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: render(in, out)}}}, nil, nil
	}
}

func errorResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ErrorScrubber returns the Scrubber for a server whose projects live under baseDir. It removes the
// server's data path from a message (leaving the project-relative path, which the caller knows),
// says "file not found" where the operating system said "open …: no such file or directory", and
// drops the repeated prefix a message gets when two layers each wrapped the error the same way.
func ErrorScrubber(baseDir string) Scrubber {
	baseDir = strings.TrimRight(baseDir, "/")
	return func(msg string) string {
		if baseDir != "" {
			msg = strings.ReplaceAll(msg, baseDir+"/", "")
			msg = strings.ReplaceAll(msg, baseDir, "")
		}
		msg = notFound(msg)
		msg = dedupeSegments(msg)
		return strings.TrimSpace(strings.ReplaceAll(msg, "\n", " "))
	}
}

// notFound rewrites "open <path>: no such file or directory" to "file not found: <path>".
func notFound(msg string) string {
	const tail = ": no such file or directory"
	for {
		i := strings.Index(msg, tail)
		if i < 0 {
			return msg
		}
		j := strings.LastIndex(msg[:i], "open ")
		if j < 0 {
			return strings.Replace(msg, tail, ": not found", 1)
		}
		msg = msg[:j] + "file not found: " + msg[j+len("open "):i] + " (list_files shows what exists)" + msg[i+len(tail):]
	}
}

// dedupeSegments collapses "a: a: b" to "a: b".
func dedupeSegments(msg string) string {
	parts := strings.Split(msg, ": ")
	out := parts[:0]
	for i, p := range parts {
		if i > 0 && p == parts[i-1] {
			continue
		}
		out = append(out, p)
	}
	return strings.Join(out, ": ")
}

// ---- small helpers ----------------------------------------------------------------------------

// hash12 prints a commit hash the way every result does: 12 characters.
func hash12(h string) string {
	if len(h) > storage.MinCommitRefLen {
		return h[:storage.MinCommitRefLen]
	}
	return h
}

// utcSecond renders an RFC3339 timestamp in UTC to the second; text that does not parse is
// returned as it is (a value this package did not make).
func utcSecond(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ts
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// indent puts two spaces before every line of text (an empty text has no lines).
func indent(text string) string {
	if text == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}

// lines joins non-empty lines with newlines.
func lines(ls ...string) string {
	out := ls[:0:0]
	for _, l := range ls {
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// scalar renders a frontmatter value on one line: scalars as they are, anything else as compact JSON.
func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return "null"
	case bool, int, int64, float64, uint64:
		return fmt.Sprint(x)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

// frontmatterLines is "key: value" per key, in key order.
func frontmatterLines(fm map[string]any) []string {
	keys := make([]string, 0, len(fm))
	for k := range fm {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+": "+strings.ReplaceAll(scalar(fm[k]), "\n", " "))
	}
	return out
}

// ---- project and namespace tools --------------------------------------------------------------

func RenderListProjects(_ ListProjectsInput, o ListProjectsOutput) string {
	return orWord(strings.Join(o.Projects, "\n"), "no projects")
}

func RenderServerInfo(_ GetServerInfoInput, o GetServerInfoOutput) string {
	return lines(
		"http "+o.HTTPListen,
		"mcp "+o.MCPListen,
		"storage "+o.StorageBaseDir,
		prefixed("external_url ", o.ExternalURL),
		cond(o.WALPending > 0, "wal_pending "+strconv.Itoa(o.WALPending)),
		cond(o.WALOldestEntryAgeSecs > 0, "wal_oldest_entry_age_s "+strconv.FormatFloat(o.WALOldestEntryAgeSecs, 'f', 0, 64)),
		cond(o.WALWriteDisabled, "wal_write_disabled"),
	)
}

func prefixed(p, v string) string {
	if v == "" {
		return ""
	}
	return p + v
}

func cond(ok bool, s string) string {
	if ok {
		return s
	}
	return ""
}

func RenderNamespaceHealth(_ NamespaceHealthInput, o NamespaceHealthOutput) string {
	var b []string
	for _, ns := range o.Report.Namespaces {
		// A namespace that is absent on disk, healthy and empty is the `default` placeholder.
		if !ns.Present && ns.Healthy && len(ns.Projects) == 0 && len(ns.Foreign) == 0 && len(ns.Orphaned) == 0 {
			continue
		}
		head := ns.Name
		if !ns.Present {
			head += " missing"
		} else if !ns.Healthy {
			head += " unhealthy"
		}
		b = append(b, head)
		for _, p := range ns.Projects {
			b = append(b, "  "+p.Name+" "+p.State)
		}
		for _, f := range ns.Foreign {
			b = append(b, "  "+f.Name+" foreign"+cond(f.Adoptable, " adoptable"))
		}
		for _, o := range ns.Orphaned {
			b = append(b, "  "+o.Name+" orphaned"+cond(len(o.Files) > 0, " ("+strings.Join(o.Files, ", ")+")"))
		}
	}
	for _, f := range o.Report.ForeignNamespaces {
		b = append(b, f.Name+" foreign"+cond(f.Adoptable, " adoptable"))
	}
	return strings.Join(b, "\n")
}

func RenderCreateProject(in CreateProjectInput, o CreateProjectOutput) string {
	if o.Existed {
		return nsProj(in.Namespace, in.ProjectName) + " already exists"
	}
	return "created " + nsProj(in.Namespace, in.ProjectName)
}

func RenderDeleteProject(in DeleteProjectInput, o DeleteProjectOutput) string {
	return "deleted " + nsProj(in.Namespace, in.ProjectName) + keptUncommitted(o.Uncommitted)
}

func RenderCreateNamespace(in CreateNamespaceInput, o CreateNamespaceOutput) string {
	if o.Existed {
		return "namespace " + in.Namespace + " already exists"
	}
	return "created namespace " + in.Namespace
}

func RenderDeleteNamespace(in DeleteNamespaceInput, _ DeleteNamespaceOutput) string {
	return "deleted namespace " + in.Namespace
}

func RenderMoveProject(in MoveProjectInput, _ MoveProjectOutput) string {
	return "moved " + nsProj(in.Namespace, in.ProjectName) + " -> " + nsProj(in.NewNamespace, in.ProjectName)
}

func RenderRenameProject(in RenameProjectInput, _ RenameProjectOutput) string {
	return "renamed " + nsProj(in.Namespace, in.ProjectName) + " -> " + nsProj(in.Namespace, in.NewProjectName)
}

func RenderRenameNamespace(in RenameNamespaceInput, _ RenameNamespaceOutput) string {
	return "renamed namespace " + in.Namespace + " -> " + in.NewNamespace
}

func RenderNamespaceRecover(_ NamespaceRecoverInput, o NamespaceRecoverOutput) string {
	return o.Message
}

func RenderRecoverProject(_ RecoverProjectInput, o RecoverProjectOutput) string {
	if o.Message != "" {
		return o.Message // nothing to recover
	}
	return "recovered " + nsProj(o.Namespace, o.Project)
}

// orWord is s, or word when s is empty: a result is never an empty text, which says nothing.
func orWord(s, word string) string {
	if s == "" {
		return word
	}
	return s
}

func nsProj(ns, p string) string {
	if ns == "" {
		ns = "default"
	}
	return ns + "/" + p
}

// ---- file tools -------------------------------------------------------------------------------

func RenderReadFile(_ ReadFileInput, o ReadFileOutput) string {
	return "etag " + o.ETag + "\n\n" + o.Content
}

func RenderReadFileAtVersion(_ ReadFileAtVersionInput, o ReadFileAtVersionOutput) string {
	return o.Content
}

func RenderReadSummary(_ ReadSummaryInput, o ReadSummaryOutput) string {
	ls := []string{
		prefixed("etag ", o.ETag),
		"size " + strconv.Itoa(o.Size),
		prefixed("modified ", utcSecond(o.ModifiedAt)),
		prefixed("heading ", o.Heading),
	}
	ls = append(ls, frontmatterLines(o.Frontmatter)...)
	if o.Excerpt != "" {
		ls = append(ls, "excerpt "+strings.ReplaceAll(strings.TrimRight(o.Excerpt, "\n"), "\n", "\n  "))
	}
	return lines(ls...)
}

func RenderWriteFile(in WriteFileInput, o WriteFileOutput) string {
	verb := "written"
	switch {
	case o.Unchanged:
		verb = "unchanged"
	case o.Replaced:
		verb = "replaced"
	}
	return verb + " " + in.Path + "\netag " + o.ETag
}

func RenderDeleteFile(in DeleteFileInput, _ DeleteFileOutput) string {
	return "deleted " + in.Path
}

func RenderAppendToFile(in AppendToFileInput, o AppendToFileOutput) string {
	return "appended " + in.Path + "\netag " + o.ETag
}

func RenderPatchFile(in PatchFileInput, o PatchFileOutput) string {
	verb := "patched"
	if o.Unchanged {
		verb = "unchanged"
	}
	return verb + " " + in.Path + "\netag " + o.ETag
}

func RenderMoveFile(in MoveFileInput, o MoveFileOutput) string {
	return lines("moved "+in.SourcePath+" -> "+in.TargetPath, "etag "+o.NewETag, cond(o.LinksRewritten > 0, "links_rewritten "+strconv.Itoa(o.LinksRewritten)))
}

func RenderCopyFile(in CopyFileInput, o CopyFileOutput) string {
	return "copied " + in.SourceNamespace + "/" + in.SourceProjectName + "/" + in.SourcePath + " -> " + in.Namespace + "/" + in.ProjectName + "/" + o.Path + "\netag " + o.ETag
}

func RenderListFiles(in ListFilesInput, o ListFilesOutput) string {
	var b []string
	for _, f := range o.Files {
		row := f
		if t := o.ModifiedAt[f]; t != "" {
			row += "  " + utcSecond(t)
		}
		b = append(b, row)
		if s, ok := o.Summaries[f]; ok {
			if s.Heading != "" {
				b = append(b, "  heading "+s.Heading)
			}
			for _, l := range frontmatterLines(s.Frontmatter) {
				b = append(b, "  "+l)
			}
		}
	}
	return orWord(strings.Join(b, "\n"), "no files")
}

// ---- history tools ----------------------------------------------------------------------------

// RenderGetHistory: one commit per line, `hash12 date op author | subject`. The date keeps the
// offset the commit was authored in; op is write, delete or move (`-` for a commit that carries
// none); the author is quoted when it holds a space.
func RenderGetHistory(_ GetHistoryInput, o GetHistoryOutput) string {
	b := make([]string, 0, len(o.History))
	for _, c := range o.History {
		op := "-"
		if m, ok := opmeta.Parse(c.Message); ok {
			op = m.Op
		}
		subject := strings.SplitN(c.Message, "\n", 2)[0]
		b = append(b, hash12(c.Hash)+" "+c.Date.Format(time.RFC3339)+" "+op+" "+quoteIfSpace(c.Author)+" | "+subject)
	}
	return orWord(strings.Join(b, "\n"), "no commits")
}

func quoteIfSpace(s string) string {
	if s == "" {
		return `""`
	}
	if strings.ContainsAny(s, " \t\"") {
		return strconv.Quote(s)
	}
	return s
}

// RenderGetDiff: `status path`, then each hunk as `@@ -old,n +new,n @@` and its lines prefixed
// " ", "-" or "+". `binary` or `suppressed <reason>` replaces the hunks when the diff was not made.
func RenderGetDiff(in GetDiffInput, o GetDiffOutput) string {
	d := o.Diff
	b := []string{d.Status + " " + d.Path}
	if d.Binary {
		b = append(b, "binary")
	}
	if d.Suppressed != "" && !(d.Binary && d.Suppressed == "binary") {
		b = append(b, "suppressed "+d.Suppressed)
	}
	for _, h := range d.Hunks {
		b = append(b, fmt.Sprintf("@@ -%d,%d +%d,%d @@", h.OldStart, h.OldLines, h.NewStart, h.NewLines))
		for _, l := range h.Lines {
			p := " "
			switch l.Op {
			case "add":
				p = "+"
			case "delete":
				p = "-"
			}
			b = append(b, p+l.Text)
		}
	}
	return strings.Join(b, "\n")
}

func RenderListFilesSince(_ ListFilesSinceInput, o ListFilesSinceOutput) string {
	b := make([]string, 0, len(o.Changes))
	for _, c := range o.Changes {
		b = append(b, c.Kind+" "+hash12(c.Hash)+" "+c.Path)
	}
	return orWord(strings.Join(b, "\n"), "no changes")
}

func RenderListDeleted(_ ListDeletedInput, o ListDeletedOutput) string {
	b := make([]string, 0, len(o.Deleted))
	for _, d := range o.Deleted {
		b = append(b, d.Path+" "+utcSecond(d.DeletedAt)+" "+hash12(d.DeletionCommit))
	}
	return orWord(strings.Join(b, "\n"), "no deleted files")
}

func RenderReviveFile(in ReviveFileInput, o ReviveFileOutput) string {
	return "revived " + o.Path
}

func RenderRestoreFile(in RestoreFileAtVersionInput, o RestoreFileAtVersionOutput) string {
	ref := hash12(o.Commit)
	if o.NoChange {
		return lines("unchanged "+o.Path+": already matches "+ref, "etag "+o.ETag)
	}
	return lines("restored "+o.Path+" to "+ref, "etag "+o.ETag)
}

// ---- search and the librarian -----------------------------------------------------------------

// RenderSearchFiles: one row per match, `path[:line] kind sim S bm25 B [chunk N] [window N]
// [resembles S path]`, the snippet on the lines after it indented two spaces; then the answer's own
// lines (`spread`, `degraded`, `notice`, `truncated`, `unindexed N`) only when set. No row prints
// `no matches` (and the lines that still apply).
func RenderSearchFiles(_ SearchFilesInput, o SearchFilesOutput) string {
	var b []string
	for _, m := range o.Matches {
		row := m.Path
		if m.Snippet != "" || m.Offset != 0 {
			row += ":" + strconv.Itoa(m.Offset)
		}
		if m.Match != "" {
			row += " " + m.Match
		}
		if m.Similarity != nil {
			row += " sim " + strconv.FormatFloat(*m.Similarity, 'f', 2, 64)
		}
		if m.Lexical != nil {
			row += " bm25 " + strconv.FormatFloat(*m.Lexical, 'f', 1, 64)
		}
		if m.ChunkOffset != nil && *m.ChunkOffset != m.Offset {
			row += " chunk " + strconv.Itoa(*m.ChunkOffset)
		}
		if m.WindowOffset != nil && *m.WindowOffset != 0 {
			row += " window " + strconv.Itoa(*m.WindowOffset)
		}
		if m.Resembles != nil {
			row += " resembles " + strconv.FormatFloat(m.Resembles.Similarity, 'f', 2, 64) + " " + m.Resembles.Path
		}
		b = append(b, row)
		if m.Snippet != "" {
			b = append(b, indentAll(m.Snippet))
		}
	}
	if len(o.Matches) == 0 {
		b = append(b, "no matches")
	}
	if o.Spread != nil {
		b = append(b, "spread "+strconv.FormatFloat(*o.Spread, 'f', 2, 64))
	}
	if o.Degraded {
		b = append(b, "degraded")
	}
	if o.Notice != "" {
		b = append(b, "notice "+strings.ReplaceAll(o.Notice, "\n", " "))
	}
	if o.Truncated {
		b = append(b, "truncated")
	}
	if o.Unindexed > 0 {
		b = append(b, "unindexed "+strconv.Itoa(o.Unindexed))
	}
	return strings.Join(b, "\n")
}

// indentAll indents every line, the empty ones too, so a block is one run of indented lines.
func indentAll(text string) string {
	ls := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for i, l := range ls {
		ls[i] = "  " + l
	}
	return strings.Join(ls, "\n")
}

// RenderAsk: `[[ref:N]] path (status)` then the passage text indented two spaces, per passage in
// rank order; `searched and found nothing` for none; `unindexed N` when the index lacked N documents.
func RenderAsk(_ AskTheLibrarianInput, o AskTheLibrarianOutput) string {
	var b []string
	for _, p := range o.Passages {
		b = append(b, p.Marker+" "+p.Path+" ("+string(p.Status)+")")
		if p.Text != "" {
			b = append(b, indentAll(p.Text))
		}
	}
	if o.SearchedAndNotFound || len(o.Passages) == 0 {
		b = append(b, "searched and found nothing")
	}
	if o.Unindexed > 0 {
		b = append(b, "unindexed "+strconv.Itoa(o.Unindexed))
	}
	return strings.Join(b, "\n")
}

// ---- subscriptions ----------------------------------------------------------------------------

func RenderSubscribe(_ SubscribeInput, o SubscribeOutput) string {
	return lines("subscribed "+o.Pattern, patternLines(o.Patterns))
}

func RenderUnsubscribe(in UnsubscribeInput, o UnsubscribeOutput) string {
	switch {
	case o.Cleared:
		var b []string
		for _, p := range o.Removed {
			b = append(b, "unsubscribed "+p)
		}
		return lines(strings.Join(b, "\n"), patternLines(o.Patterns))
	case !o.Unsubscribed:
		return lines("not subscribed "+in.Pattern, patternLines(o.Patterns))
	}
	return lines("unsubscribed "+in.Pattern, patternLines(o.Patterns))
}

func patternLines(ps []string) string {
	if len(ps) == 0 {
		return "no subscriptions"
	}
	return "subscriptions:\n  " + strings.Join(ps, "\n  ")
}
