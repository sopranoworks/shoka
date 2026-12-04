// Package configload is the shared strict-YAML config loader for the Shoka
// family of services (Shoka, GitCote, and — once it grows a config file —
// Rohrpost). Each service defines its OWN config struct (the section fields are
// inherently per-service); this package owns only the generic loading MECHANISM
// they all need: decode a YAML file into that struct with "known fields"
// (strict) decoding, so an unknown or misplaced key is a hard error naming the
// offending key + line rather than being silently dropped.
//
// Silent-drop was the real bug this strictness guards against: a typo'd or
// wrongly-nested setting (e.g. dump_http one level too high) would take effect
// nowhere with no error, discoverable only by restart-and-trial-connect. Every
// caller wants exactly that guarantee, so it lives here once instead of being
// copy-pasted (it was, near-verbatim, in Shoka's internal/config and GitCote's
// cmd/gitcote/config.go, the latter held in sync only by "matches Shoka"
// comments).
package configload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// Load reads the YAML file at path and strict-decodes it into *cfg. It is the
// file-reading convenience over Decode; see Decode for the decoding contract.
// A read error is returned wrapped; the caller supplies its own defaulting and
// validation on the populated struct afterwards.
func Load[T any](path string, cfg *T) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}
	return Decode(data, cfg)
}

// Decode strict-decodes YAML bytes into *cfg. Strict means KnownFields(true):
// an unrecognised or misplaced key fails the decode with an error naming the
// offending key and line — never a silent drop. An empty document (io.EOF) is
// NOT an error: it decodes to an all-defaults config (*cfg left at its zero
// value), so the caller's own defaulting/validation runs identically to an
// all-defaults file. Decode exists separately from Load so callers holding the
// bytes already (or decoding from a non-file source) get the same semantics
// without a file read.
//
// A file that cannot be read as it is written is refused, with the key named: a value of the
// wrong type under any key, a fraction where a whole number goes, and anything in a second
// document, which would otherwise not be read at all.
func Decode[T any](data []byte, cfg *T) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	err := dec.Decode(cfg)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if wrong := misread(data, reflect.TypeOf(cfg)); len(wrong) > 0 {
		if err != nil {
			return fmt.Errorf("parse config YAML: %w\n%s", err, strings.Join(wrong, "\n"))
		}
		return fmt.Errorf("parse config YAML: %s", strings.Join(wrong, "\n"))
	}
	if err == nil {
		err = OneDocument(data)
	}
	if err != nil {
		return fmt.Errorf("parse config YAML: %w", err)
	}
	return nil
}
