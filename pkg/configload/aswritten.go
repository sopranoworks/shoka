package configload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// misread is what of the document cannot be read into a value of type t as it is written, each
// with the key it stands under: a value of the wrong type, and a fraction where a whole number
// goes, which the decoder would cut off without a word. A document that does not parse yields
// nothing here; the decoder says why.
func misread(data []byte, t reflect.Type) []string {
	var doc yaml.Node
	if yaml.NewDecoder(bytes.NewReader(data)).Decode(&doc) != nil || len(doc.Content) == 0 {
		return nil
	}
	return faults(doc.Content[0], t, "")
}

var unmarshaler = reflect.TypeOf((*yaml.Unmarshaler)(nil)).Elem()

func faults(n *yaml.Node, t reflect.Type, key string) []string {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	at := func(why string) []string {
		name := key
		if name == "" {
			name = "(the document)"
		}
		return []string{fmt.Sprintf("key %s (line %d): %s", name, n.Line, why)}
	}
	whole := func() []string {
		if err := n.Decode(reflect.New(t).Interface()); err != nil {
			return at(strings.TrimSpace(err.Error()))
		}
		return nil
	}
	if reflect.PointerTo(t).Implements(unmarshaler) {
		return whole()
	}
	var out []string
	switch {
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		fields := map[string]reflect.Type{}
		fieldsOf(t, fields)
		for i := 0; i+1 < len(n.Content); i += 2 {
			if ft, ok := fields[n.Content[i].Value]; ok {
				out = append(out, faults(n.Content[i+1], ft, join(key, n.Content[i].Value))...)
			}
		}
	case t.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			out = append(out, faults(n.Content[i+1], t.Elem(), join(key, n.Content[i].Value))...)
		}
	case (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) && n.Kind == yaml.SequenceNode:
		for i, c := range n.Content {
			out = append(out, faults(c, t.Elem(), fmt.Sprintf("%s[%d]", key, i))...)
		}
	case t.Kind() >= reflect.Int && t.Kind() <= reflect.Uint64 && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!float":
		return at(fmt.Sprintf("%s is not a whole number", n.Value))
	case t.Kind() == reflect.Interface:
	default:
		return whole()
	}
	return out
}

func fieldsOf(t reflect.Type, into map[string]reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if strings.Contains(opts, "inline") {
			if f.Type.Kind() == reflect.Struct {
				fieldsOf(f.Type, into)
			}
			continue
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		into[name] = f.Type
	}
}

func join(key, name string) string {
	if key == "" {
		return name
	}
	return key + "." + name
}

// OneDocument refuses what follows the first document, which no value would be read from.
// Markers with nothing between them hold nothing and are let be. Decode asks it; a caller that
// rewrites the bytes before decoding them asks it of the bytes as they were written.
func OneDocument(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for i := 0; ; i++ {
		var doc yaml.Node
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if i == 0 || len(doc.Content) == 0 {
			continue
		}
		n := doc.Content[0]
		if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" {
			continue
		}
		holding := ""
		if n.Kind == yaml.MappingNode && len(n.Content) > 0 {
			holding = ", holding key " + n.Content[0].Value
		}
		return fmt.Errorf("a second document begins at line %d%s: a configuration file is one document, and nothing after the first would be read", n.Line, holding)
	}
}
