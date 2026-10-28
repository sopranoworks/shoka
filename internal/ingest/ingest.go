// Package ingest is the single source of truth for byte-faithful file ingest:
// decoding a write's content per its content_encoding and enforcing the closed
// markdown/json/yaml format allowlist. It is shared by every server-side write
// front door — the MCP write_file tool (internal/tools), the WebUI /ws/ui
// SAVE_FILE handler and the shoka-cli upload route (internal/ui) — so the base64 + allowlist rule has ONE
// implementation, never a divergent copy (B-28 external file drag-and-drop add).
package ingest

import (
	"encoding/base64"
	"fmt"
	"path/filepath"
	"strings"
)

// allowedExts is the CLOSED set of file extensions accepted on EVERY write that
// flows through DecodeContent — both the default utf8 path and the base64 ingest
// path. It admits only the formats a coding agent can actually consume — markdown
// / json / yaml — and rejects everything else, including extensionless paths, so a
// file an agent cannot use is refused at the boundary regardless of encoding.
// Extension-based and case-insensitive; no content sniffing (predictable, no
// guessing). The restriction binds every client using write_file (and the web
// SAVE_FILE), as B-46c's directive instructed: the earlier base64-only scoping was
// a defect, corrected 2026-06-22 so the utf8 (default) path is gated too.
var allowedExts = map[string]bool{
	".md":       true,
	".markdown": true,
	".json":     true,
	".yaml":     true,
	".yml":      true,
}

// AllowedFormats is the human-facing list for error messages, in a stable order
// (kept in sync by hand with allowedExts — the set is tiny and closed).
const AllowedFormats = ".md, .markdown, .json, .yaml, .yml"

// IsAllowedFormat reports whether path carries an extension in the closed ingest
// allowlist (case-insensitive). An extensionless path returns false.
func IsAllowedFormat(path string) bool {
	return allowedExts[strings.ToLower(filepath.Ext(path))]
}

// CheckFormat is the allowlist half of DecodeContent on its own, for a front door
// whose content arrives as raw bytes (the shoka-cli upload route) and so has nothing to
// decode: it returns the same user-facing message and "format_rejected" reason when path
// is outside the allowlist.
func CheckFormat(path string) (msg, reason string, ok bool) {
	if !IsAllowedFormat(path) {
		return fmt.Sprintf("unsupported file format for ingest: %q; allowed formats are %s", path, AllowedFormats), "format_rejected", false
	}
	return "", "", true
}

// DecodeContent resolves a write's content to the raw bytes to store, honouring
// encoding. For BOTH the utf8 (default) and base64 paths it first enforces the
// format allowlist (so the restriction binds every client server-side, on every
// write), then — for base64 — decodes. It returns the bytes to write, or a
// user-facing message + structured reason when the input is rejected (caller turns
// these into an error result). ok is false on rejection.
//
// Reason values on rejection: "format_rejected" (utf8 or base64 path, extension
// outside the allowlist) and "invalid_encoding" (an unknown content_encoding, or
// malformed base64 content).
func DecodeContent(path, content, encoding string) (out, msg, reason string, ok bool) {
	switch encoding {
	case "", "utf8":
		if msg, reason, ok := CheckFormat(path); !ok {
			return "", msg, reason, false
		}
		// Literal text — the default behaviour, now gated by the same allowlist.
		return content, "", "", true
	case "base64":
		if msg, reason, ok := CheckFormat(path); !ok {
			return "", msg, reason, false
		}
		decoded, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			return "", fmt.Sprintf("invalid base64 content: %v", err), "invalid_encoding", false
		}
		return string(decoded), "", "", true
	default:
		return "", fmt.Sprintf("unsupported content_encoding %q; use \"utf8\" or \"base64\"", encoding), "invalid_encoding", false
	}
}
