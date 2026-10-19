package archlint

// The request pool (2026-09-07): no inference request leaves this process except from a
// pool worker.
//
// Every request that costs an endpoint a decode — a chat completion, an embedding, a
// rerank scoring — is issued by one of a fixed set of provider methods in
// pkg/librarian/llm and pkg/librarian, and each of those is reached only from inside a
// closure handed to the pool (`submit`). The bound the three pools enforce is only a bound
// if nothing walks past them, and two things did until this rule existed: the capturing
// client built its own SDK client and called it directly, and the bench's context probe
// posted to chat/completions with a bare http.Client from a package that never imported
// the pool. internal/archlint/one_owner_test.go could not see either — it holds who may
// call the CONSTRUCTORS, not what the constructors' results do.
//
// # What is checked, and how far it reaches
//
// Three things, syntactically, over every non-test .go file in both modules:
//
//  1. An SDK request call — the selector chains the three SDKs use for an inference
//     (`Chat.Completions.New`, `Messages.New`, `Embeddings.New`, `Models.GenerateContent`,
//     `Models.EmbedContent`) — and a raw POST toward an inference path (an http request
//     built with http.MethodPost, or http.Post, in a function whose string literals name
//     one) appear ONLY inside the named provider request methods.
//  2. A provider type is constructed ONLY in its constructor, and every constructor's
//     result goes straight behind a door (`pooled`, `queued`) — so a provider value never
//     exists outside one.
//  3. In pkg/librarian/llm, every call through a door's `inner` field is inside a func
//     literal handed to `submit`, except the metadata reads that cost no decode
//     (`statedInputCapacity`, `ContextWindow`). The ranking providers' request methods
//     are reached through the same rule: the role's queued ranker calls `inner.rank`
//     inside its submit closure, and nothing else calls a provider.
//
// What this cannot see: a dynamic dispatch through an interface value is invisible to a
// parser, so the rule reads the SHAPE (provider values live only behind doors; doors reach
// them only inside submit closures) rather than proving the call graph. The dynamic half
// is the wiring pins in pkg/librarian/llm (TestNewClientIsPooled, TestNewEmbedderIsQueued,
// TestTheChatBoundIsTheSettingAndTwoClientsShareIt, TestTheConsumerCountIsTheSetting) and
// (TestCrossEncoder_ConcurrentRankingsDoNotOverlap, TestHosted_TwoRankingsAreAtTheServiceAtOnceByDefault),
// which measure the peak at a stand-in through the constructors.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/ast"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// sdkRequestSuffixes are the selector chains of the three SDKs' inference calls.
var sdkRequestSuffixes = []string{
	"Chat.Completions.New",
	"Messages.New",
	"Embeddings.New",
	"Models.GenerateContent",
	"Models.EmbedContent",
}

// inferencePaths are the path fragments a raw HTTP request toward an inference endpoint
// carries. `/models` alone is a catalogue read and is not one.
var inferencePaths = []string{"chat/completions", "/embeddings", "/rerank", ":rank", "/messages", "generateContent", "embedContent"}

// providerRequestMethods are the only functions in the tree that may issue an inference
// request, as "receiver type.method".
var providerRequestMethods = map[string]bool{
	"openaiClient.CreateMessage":    true,
	"anthropicClient.CreateMessage": true,
	"geminiClient.CreateMessage":    true,
	"openaiEmbedder.Embed":          true,
	"openaiEmbedder.EmbedBatch":     true,
	"geminiEmbedder.Embed":          true,
	"crossEncoderRanker.scorePair":  true,
	// The three services that score a whole list in one request share ONE request
	// method (pkg/librarian/llm, rank_list.go, listRanker.rank): what each of them is —
	// the address, the credential, the body, the reading of its own reply — is supplied
	// to it, and none of those four issues anything.
	"listRanker.rank": true,
}

// providerTypes are the types those methods hang off, and the constructor each may be
// built in. A composite literal of one of these anywhere else is an offence.
var providerTypes = map[string]string{
	"openaiClient":       "newOpenAIClient|NewCapturingClient",
	"anthropicClient":    "newAnthropicClient",
	"geminiClient":       "newGeminiClient",
	"openaiEmbedder":     "newOpenAIEmbedder",
	"geminiEmbedder":     "newGeminiEmbedder",
	"crossEncoderRanker": "newCrossEncoderRanker",
	"voyageRanker":       "newVoyageRanker",
	"cohereRanker":       "newCohereRanker",
	"googleRanker":       "newGoogleRanker",
	"listRanker":         "newVoyageRanker|newCohereRanker|newGoogleRanker",
}

// providerConstructors are the calls whose result must go straight to a door, and the
// door each must go to.
var providerConstructors = map[string]string{
	"newOpenAIClient":       "pooled",
	"newAnthropicClient":    "pooled",
	"newGeminiClient":       "pooled",
	"newOpenAIEmbedder":     "queued",
	"newGeminiEmbedder":     "queued",
	"newCrossEncoderRanker": "ranked",
	"newVoyageRanker":       "ranked",
	"newCohereRanker":       "ranked",
	"newGoogleRanker":       "ranked",
}

// innerReadsWithoutADecode are the calls through a door's inner that cost the endpoint
// nothing and so may be made outside a pool worker.
var innerReadsWithoutADecode = map[string]bool{"statedInputCapacity": true, "ContextWindow": true}

// selectorChain renders a.b.c.D for a call's Fun, or "" when it is not a selector chain.
func selectorChain(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if base := selectorChain(x.X); base != "" {
			return base + "." + x.Sel.Name
		}
		return ""
	case *ast.CallExpr:
		return selectorChain(x.Fun) + "()"
	case *ast.IndexExpr:
		return selectorChain(x.X)
	}
	return ""
}

// receiverType is the bare type name of a method's receiver, or "" for a function.
func receiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func qualifiedFunc(fn *ast.FuncDecl) string {
	if r := receiverType(fn); r != "" {
		return r + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// stringLiterals collects every string literal under n.
func stringLiterals(n ast.Node) []string {
	var out []string
	ast.Inspect(n, func(m ast.Node) bool {
		if lit, ok := m.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			out = append(out, lit.Value)
		}
		return true
	})
	return out
}

func namesAnInferencePath(lits []string) bool {
	for _, l := range lits {
		for _, p := range inferencePaths {
			if strings.Contains(l, p) {
				return true
			}
		}
	}
	return false
}

// TestNoInferenceRequestIsIssuedOutsideAPoolWorker is the rule, in its three parts.
func TestNoInferenceRequestIsIssuedOutsideAPoolWorker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoInferenceRequestIsIssuedOutsideAPoolWorker")()
	var offenders []string
	offend := func(rel string, pos token.Pos, fset *token.FileSet, what string) {
		offenders = append(offenders, rel+": "+what)
	}
	seenProviderMethods := map[string]bool{}

	walkProduction(t, func(rel string, f *ast.File) {
		inLLM := strings.HasPrefix(rel, "pkg/librarian/llm/")

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := qualifiedFunc(fn)
			isProviderMethod := providerRequestMethods[name]
			if isProviderMethod {
				seenProviderMethods[name] = true
			}
			lits := stringLiterals(fn.Body)

			// Which func literals in this function are handed to submit / Rank.
			submitClosures := map[*ast.FuncLit]bool{}
			ast.Inspect(fn.Body, func(m ast.Node) bool {
				call, ok := m.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := calleeName(call.Fun)
				if callee != "submit" && callee != "Rank" {
					return true
				}
				for _, arg := range call.Args {
					if lit, ok := arg.(*ast.FuncLit); ok {
						submitClosures[lit] = true
					}
				}
				return true
			})
			// insideSubmit reports whether pos lies within one of them.
			insideSubmit := func(pos token.Pos) bool {
				for lit := range submitClosures {
					if lit.Pos() <= pos && pos <= lit.End() {
						return true
					}
				}
				return false
			}

			ast.Inspect(fn.Body, func(m ast.Node) bool {
				switch x := m.(type) {
				case *ast.CallExpr:
					chain := selectorChain(x.Fun)
					// 1. SDK inference calls only in provider request methods.
					for _, suf := range sdkRequestSuffixes {
						if strings.HasSuffix(chain, suf) && !isProviderMethod {
							offend(rel, x.Pos(), nil, name+" issues "+suf+" outside a provider request method")
						}
					}
					// 1. A raw POST toward an inference path, likewise.
					if (strings.HasSuffix(chain, "http.Post") || strings.HasSuffix(chain, ".Do")) &&
						!isProviderMethod && namesAnInferencePath(lits) && mentionsPost(fn.Body) {
						offend(rel, x.Pos(), nil, name+" posts to an inference path with a bare http client")
					}
					// 2. A provider constructor's result goes straight behind a door.
					if door, ok := providerConstructors[calleeName(x.Fun)]; ok && !isDoorArgument(fn.Body, x, door) && name != "newProviderClient" {
						offend(rel, x.Pos(), nil, name+" calls "+calleeName(x.Fun)+" without handing the result to "+door)
					}
					// 3. Calls through a door's inner, in llm, only inside a submit closure.
					if inLLM && strings.Contains(chain, ".inner.") {
						method := chain[strings.LastIndex(chain, ".")+1:]
						if !innerReadsWithoutADecode[method] && !insideSubmit(x.Pos()) {
							offend(rel, x.Pos(), nil, name+" calls "+chain+" outside a submit closure")
						}
					}
					// 3. A ranking provider's request method (scorePair, rank) only from
					// inside a provider — where it is that provider's own loop — or from
					// a submit closure. pkg/librarian holds no ranking code since
					// 2026-09-07; the rule is stated for llm.
					if inLLM && !strings.HasSuffix(name, "Ranker.rank") && !strings.HasSuffix(name, "Ranker.verify") {
						switch calleeName(x.Fun) {
						case "scorePair":
							if !insideSubmit(x.Pos()) {
								offend(rel, x.Pos(), nil, name+" calls scorePair outside a provider or the ranking's closure")
							}
						}
					}
				case *ast.CompositeLit:
					// 2. A provider type is built only in its constructor.
					if id, ok := x.Type.(*ast.Ident); ok {
						if ctors, isProvider := providerTypes[id.Name]; isProvider {
							allowed := false
							for _, c := range strings.Split(ctors, "|") {
								if fn.Name.Name == c {
									allowed = true
								}
							}
							if !allowed {
								offend(rel, x.Pos(), nil, name+" builds a "+id.Name+" outside its constructor")
							}
						}
					}
				}
				return true
			})
		}
	})

	for m := range providerRequestMethods {
		if !seenProviderMethods[m] {
			t.Errorf("provider request method %s was not found: the allowlist no longer matches the tree", m)
		}
	}
	if len(offenders) > 0 {
		sort.Strings(offenders)
		t.Errorf("an inference request can leave the process outside a pool worker:\n  %s\n"+
			"Every request that costs a decode goes through the role's pool (pkg/librarian/llm, "+
			"pool.go); a path around it is a path the bound does not cover.",
			strings.Join(offenders, "\n  "))
	}
}

// mentionsPost reports whether a function body names http.MethodPost or http.Post.
func mentionsPost(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(m ast.Node) bool {
		if sel, ok := m.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "http" && (sel.Sel.Name == "MethodPost" || sel.Sel.Name == "Post") {
				found = true
			}
		}
		return !found
	})
	return found
}

// isDoorArgument reports whether the constructor call is, directly or through a local
// variable assigned from it, an argument of a call to the named door.
func isDoorArgument(body *ast.BlockStmt, ctor *ast.CallExpr, door string) bool {
	// The direct shape: door(ctor(...), ...).
	direct := false
	names := map[string]bool{}
	ast.Inspect(body, func(m ast.Node) bool {
		switch x := m.(type) {
		case *ast.CallExpr:
			if calleeName(x.Fun) == door {
				for _, a := range x.Args {
					if a == ctor {
						direct = true
					}
					if id, ok := a.(*ast.Ident); ok {
						names[id.Name] = true
					}
				}
			}
		case *ast.AssignStmt:
			// inner = ctor(...) / inner := ctor(...), where inner is later a door's argument.
			for i, rhs := range x.Rhs {
				if rhs == ctor && i < len(x.Lhs) {
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						names["="+id.Name] = true
					}
				}
			}
		}
		return true
	})
	if direct {
		return true
	}
	for n := range names {
		if strings.HasPrefix(n, "=") && names[n[1:]] {
			return true
		}
	}
	return false
}
