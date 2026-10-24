package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One shape for three roles (2026-09-05). Chat, embedder and reranker each bound what
// reaches their own model, and for a few hours on the day these keys were separated they
// were separated into three DIFFERENT shapes: one in tokens at the librarian root, two in
// bytes, one of those in a nested block. An operator reading the file saw three unrelated
// settings for one kind of thing.
//
// § 4 asks whether the shape is checkable statically. It is, in two rules, and this file
// is those two rules read off the struct tags rather than off the documentation:
//
//  1. **The unit is tokens.** Every bound at this boundary is stated in tokens and reaches
//     bytes by the ceiling — a token spans at least one byte, so at most N bytes is at most
//     N tokens. So no key here is spelled in bytes, and a future one that is fails here.
//
//  2. **Each role's bound sits beside that role's model key.** Not "all three at the root":
//     a limit is only useful next to the address it applies to, and the embedder's address
//     lives in the embedding block with five other properties of that endpoint.
//
// What is NOT pinned, because it is a judgement and not a rule: that chat's key is
// unprefixed. Under `librarian:` the chat model's keys are all unprefixed — `provider`,
// `model`, `base_url`, `max_steps`, `temperature`, `request_timeout` — so prefixing this
// one alone would make it the only chat key that names chat. See LLMConfig.ContextTokens.

// yamlKeys reads the yaml tag names declared on a struct type, in declaration order.
func yamlKeys(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("yaml")
		if tag == "" || tag == "-" {
			continue
		}
		out = append(out, strings.Split(tag, ",")[0])
	}
	return out
}

// TestOneShape_EveryBoundAtThisBoundaryIsStatedInTokens is § 4's static pin, first rule.
//
// It is a NEGATIVE check on purpose: naming the three keys would pass while a fourth was
// added in bytes beside them, which is exactly how the three shapes arose. What it holds is
// that nothing in either block is spelled `..._bytes` — the boundary states tokens, and the
// conversion to bytes happens inside Shoka, once, at the ceiling.
func TestOneShape_EveryBoundAtThisBoundaryIsStatedInTokens(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOneShape_EveryBoundAtThisBoundaryIsStatedInTokens")()
	for _, block := range []struct {
		name string
		typ  reflect.Type
	}{
		{"librarian", reflect.TypeOf(LLMConfig{})},
		{"librarian.embedding", reflect.TypeOf(ClassifierConfig{})},
	} {
		for _, k := range yamlKeys(block.typ) {
			assert.False(t, strings.HasSuffix(k, "_bytes"),
				"%s.%s states a size in BYTES: this boundary states tokens, and the ceiling "+
					"converts (a token spans at least one byte, so at most N bytes is at most "+
					"N tokens). If it truly is a byte count, it is not one of the three role "+
					"bounds and this pin needs an argued exception.", block.name, k)
		}
	}
}

// TestOneShape_EachRolesBoundSitsBesideThatRolesModel is § 4's static pin, second rule (the
// chat role's context_tokens went with the composing loop; two roles keep a bound), and
// it is the answer to "why would a reader looking for the embedder's limit look under
// `embedding`": because that is where the embedder's model is, and they cannot have
// configured the endpoint without having been there.
//
// A key moved to another block — the embedder's limit hoisted to the root, say — passes
// every other pin in this repository and fails this one.
func TestOneShape_EachRolesBoundSitsBesideThatRolesModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOneShape_EachRolesBoundSitsBesideThatRolesModel")()
	llmKeys := yamlKeys(reflect.TypeOf(LLMConfig{}))
	classifierKeys := yamlKeys(reflect.TypeOf(ClassifierConfig{}))

	for _, c := range []struct {
		role, bound, model string
		keys               []string
	}{
		{"rerank", "rerank_input_tokens", "rerank_model", llmKeys},
		{"embedder", "embedding_input_tokens", "embedding_model", classifierKeys},
	} {
		t.Run(c.role, func(t *testing.T) {
			require.Contains(t, c.keys, c.bound,
				"the %s role's bound is not declared where this pin expects it", c.role)
			require.Contains(t, c.keys, c.model,
				"the %s role's model key is not in the same block as its bound", c.role)
			assert.True(t, strings.HasSuffix(c.bound, "_tokens"),
				"%s does not state its unit in its name", c.bound)
		})
	}
}
