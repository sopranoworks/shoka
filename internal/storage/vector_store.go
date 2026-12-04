package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/document"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// errVectorNotConfigured is vectorFor's and vectorSubmit's shared sentinel for
// "there is no vector configuration to open or build against right now" — a
// configuration cleared between a pass's own check and a given file, never the
// endpoint having stopped serving (open.md item DR). A shared value lets a
// caller tell this ONE cause apart from every other per-file failure with
// errors.Is, not a string compare.
var errVectorNotConfigured = errors.New("vectorindex: not configured")

// VectorIndexConfig holds the embedder configuration needed to operate the
// per-project vector index. When nil/zero the vector index is disabled and the
// write path is unaffected.
//
// The fields below Dimensions carry the portability + identity inputs
// (revise-chunking-portability, refine-model-identity): Provider/BaseURL identify
// the backend; MaxInputTokens overrides the derived request width (0 = ask the
// endpoint); EndpointKind / ModelIdentity let the operator assert model identity
// explicitly rather than relying on Shoka's auto-classification.
//
// There is no similarity floor here any more (2026-09-04, open.md H). The store held one
// — MinSimilarity, over defaultMinSimilarity — and applied it in the cosine scan before
// the ranking saw a document. How far from the question a document may sit is the
// CALLER's coarse choice now, carried in the question and read by the meaning
// retrieval to bound its own scan (search.Band, search.Q.AtBand, projectCorpus.Meanings).
type VectorIndexConfig struct {
	// Embedder is asked, via an OPTIONAL llm.InputCapacityAsker type assertion inside
	// deriveInputBound, what input width it will take (open.md item BP). The interface
	// stays optional by design — a stand-in embedder in a test has no endpoint to ask —
	// but a WRAPPER around a real embedder (a cache, a timer, a rate limiter) must forward
	// it or deriveInputBound silently falls to the blind resting-width fallback for every
	// corpus built through it, with nothing red to say so. internal/librariansrc/libbench's
	// two production wrappers (CachingEmbedder, timedEmbedder) forward it for this reason;
	// a new wrapper written anywhere in this repository should do the same, the way it
	// already must forward llm.BatchEmbedder and llm.Dispatcher.
	Embedder   llm.Embedder
	Model      string
	Dimensions int // 0 = determine lazily from first embed response

	Provider string
	BaseURL  string
	// MaxInputTokens is the operator's own bound, in TOKENS, on the largest text sent
	// to this endpoint in one request — librarian.embedding.embedding_input_tokens.
	// It is rung 1 of deriveInputBound and it reaches bytes by the same CEILING every
	// rung below it uses: at most N bytes is at most N tokens, no ratio and no margin.
	// 0 means the ladder asks the endpoint.
	MaxInputTokens int
	EndpointKind   string // "" | "official" | "local" | "unknown"
	ModelIdentity  string // "" = derive
}

// vectorPath returns a project's vector index DB path:
// <base_dir>/<namespace>/@<project>.vector.db
func (s *FSGitStorage) vectorPath(namespace, projectName string) string {
	if namespace == "" {
		namespace = "default"
	}
	return filepath.Join(s.baseDir, namespace, "@"+projectName+".vector.db")
}

// VectorIndexPath returns a project's vector index DB path on disk, so a caller that
// needs to know what the index COSTS (its byte size) can ask without re-deriving the
// naming scheme itself (open.md item BX). It names the path whether or not the file
// exists yet; a caller that wants the size stats it and reads ErrNotExist as "not built".
func (s *FSGitStorage) VectorIndexPath(namespace, projectName string) string {
	return s.vectorPath(namespace, projectName)
}

// SetVectorConfig injects or swaps the embedder configuration. This is called
// at startup and on config live-reload. When cfg is nil (embedding not
// configured or deactivated), the vector index is disabled but existing stores
// are left on disk (they'll be valid if the same model is re-enabled later).
// When the model changes, all in-memory stores are discarded so the next write
// or sweep detects the mismatch and rebuilds.
func (s *FSGitStorage) SetVectorConfig(cfg *VectorIndexConfig) {
	// Both derivations ask the endpoint — deriveInputBound sends a metadata read and
	// may send a probe, deriveModelIdentity may read /api/tags — so both run BEFORE the
	// lock is taken. They were inside it while the only request was a 2s digest read;
	// an embedding probe is not that, and a reader of the bound has no business waiting
	// on the network. Both still resolve ONCE per configuration, with the result cached
	// in the conditions below, so a per-project reconcile re-asks nothing.
	var (
		bound    inputBound
		identity string
		kind     string
	)
	var endpoint endpointIdentity
	if cfg != nil {
		// The identity first, because the remembered limit is looked up BY it, and the
		// bound last, because rung 2 is that lookup. The order is the ladder's: what is
		// already known about this endpoint is asked for before the endpoint is asked
		// anything, which is what makes a restart cost no refusals.
		identity, kind = deriveModelIdentity(cfg)
		endpoint = endpointIdentity{
			Provider:      cfg.Provider,
			BaseURL:       cfg.BaseURL,
			Model:         cfg.Model,
			ModelIdentity: identity,
		}
		bound = deriveInputBound(cfg, s.rememberedInputLimit(endpoint))
	}

	var unknownIdentity string
	s.vecMu.Lock()
	oldCfg := s.vecConfig
	s.vecConfig = cfg
	if cfg != nil {
		s.vecMaxBytes = bound.MaxBytes
		s.vecEndpoint = endpoint
		s.vecCond = BuildConditions{
			SchemaVersion:     vectorindex.CurrentSchemaVersion,
			Model:             cfg.Model,
			Provider:          cfg.Provider,
			BaseURL:           cfg.BaseURL,
			ChunkerVersion:    chunking.RuleVersion,
			MaxBytes:          s.vecMaxBytes,
			EmbedInputVersion: embedInputVersion,
			ModelIdentity:     identity,
		}
		s.vecExtraMeta = s.vecCond.extraMeta()
		if kind == "unknown" {
			unknownIdentity = identity
		}
	}
	s.vecMu.Unlock()

	// Which rung of deriveInputBound's ladder supplied the bound, said once per
	// configuration. A bound that is wrong is diagnosed by knowing where it came from,
	// and "fallback" here is the reading that means nobody asked and nobody answered.
	//
	// `stated_tokens` was `max_input_tokens` until 2026-09-05, which named a
	// configuration key — so a reader could take it for what they had set when it is
	// the TOKEN LIMIT some rung stated, and 0 whenever no rung stated one (which is now
	// only the accepted-probe rung, the one place a byte number is not inferred).
	if cfg != nil {
		s.log().Info("vector index: the embedder's input bound",
			"max_bytes", bound.MaxBytes, "source", bound.Source, "stated_tokens", bound.Tokens)
		// The silent-truncation check (item AD) is deliberately NOT run here: this call
		// is a live-reload caller's, and it must not pay a second network round trip,
		// nor call Embed on an embedder the vector worker may already be using
		// concurrently. probeConfigOnce runs it lazily, on the worker's own goroutine,
		// the first time the sweep or the write path touches this exact configuration.
	}

	// One-time WARN when identity cannot be guaranteed (unrecognized endpoint):
	// a same-name weight change there is not auto-detected; the operator must force
	// a rebuild after a known model update (refine-model-identity §2.3).
	if unknownIdentity != "" && s.vecIdentityWarned.CompareAndSwap(false, true) {
		s.log().Warn("vector index: embedder identity cannot be guaranteed for this endpoint; "+
			"a same-name weight change will not be auto-detected — force a rebuild after a known model update",
			"model_identity", unknownIdentity)
	}

	// Detect model change: if the old and new configs have different models,
	// discard all in-memory vector stores and forget per-project readiness. The
	// on-disk .vector.db files are left; the sweep or next write detects the
	// BuildConditions mismatch and rebuilds from scratch.
	if oldCfg != nil && cfg != nil && oldCfg.Model != cfg.Model {
		// waits: wide, the close of the vector store of every project; because a model change
		// replaces them all.
		s.discardAllVectorStores()
		s.vecStoreMu.Lock()
		s.vecPass = make(map[string]vecPassResult)
		s.vecStoreMu.Unlock()
		s.log().Info("vector index: model changed, discarded in-memory stores",
			"old_model", oldCfg.Model, "new_model", cfg.Model)
	}
}

// vectorMaxBytes returns the derived request width under the lock — what one embedding
// request carries; not a chunk bound, since 2026-09-06.
func (s *FSGitStorage) vectorMaxBytes() int {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	return s.vecMaxBytes
}

// adoptStatedInputLimit takes a limit the endpoint stated in a refusal and makes it the
// BOUND — what every file cut after this one is cut at, on every project this deployment
// serves, and what the next start begins with.
//
// # It is the endpoint's number and it is adopted whole
//
// Nothing is multiplied by anything. The endpoint said tokens; the ceiling that every
// rung of deriveInputBound uses says that at most N bytes is at most N tokens, so N
// tokens becomes N bytes and there is no ratio, no margin and no table anywhere on this
// path. What the refusal said is what the bound is.
//
// # It only ever DESCENDS
//
// A stated limit that is not narrower than the bound in force changes nothing and is not
// written down. That is not caution, it is the ceiling: a bound of B bytes already
// satisfies any limit of B tokens or more, so there is nothing to correct, and widening
// on the strength of a refusal would be reading a complaint as permission. Every
// correction in this design descends and nothing ascends (llm.RestingInputTokens), and
// this is that rule at the one place a number arrives from outside.
//
// # What happens to work already in flight
//
// Nothing is recalled and nothing is re-sent. The files whose requests the dispatcher is
// already holding were cut at the old bound and are finished at it; the refused file's
// own rescue has already run (embedNarrowed, which this is deliberately called AFTER, so
// that what happens to a refused file is exactly what happened to it before this
// existed). What changes is the next call to vectorSubmit, which reads vectorMaxBytes
// per file.
//
// The vectors already WRITTEN at the old bound are a different matter, and they are not
// this function's decision: max_bytes is a build condition, so lowering it makes every
// stored chunk's conditions stale and the next sweep's storedBuildConditions.firstDiff
// discards those stores and rebuilds them — at the new bound, against an endpoint that
// no longer refuses. That is the existing rule for a changed bound, applied to a bound
// that changed itself, and it is why the corpus-level cost of a wrong first guess is one
// rebuild rather than one refusal per file per sweep for ever.
//
// # It is not a parse
//
// The number comes from llm.InputLimitFrom, which reads two named JSON fields and no
// prose, and returns nil for every shape it does not recognise — in which case this does
// nothing at all and the bound stands. No vendor is branched on and no message is read.
func (s *FSGitStorage) adoptStatedInputLimit(err error) {
	lim := llm.InputLimitFrom(err)
	if lim == nil || lim.MaxTokens <= 0 {
		return
	}
	// The same ceiling every rung of the ladder converts by, called and not restated.
	adopted := bytesFor(lim.MaxTokens)
	s.vecMu.Lock()
	if s.vecConfig == nil || adopted.MaxBytes >= s.vecMaxBytes {
		s.vecMu.Unlock()
		return
	}
	was := s.vecMaxBytes
	s.vecMaxBytes = adopted.MaxBytes
	s.vecCond.MaxBytes = s.vecMaxBytes
	s.vecExtraMeta = s.vecCond.extraMeta()
	endpoint := s.vecEndpoint
	s.vecMu.Unlock()

	s.rememberInputLimit(endpoint, lim.MaxTokens)
	s.log().Info("vector index: the endpoint stated its own input limit, and it is the bound now",
		"max_bytes", adopted.MaxBytes, "source", llm.InputSourceRefusal,
		"stated_tokens", adopted.Tokens, "was_max_bytes", was)
}

// currentConditions returns the cached BuildConditions with Dimensions set to the
// live resolved value (0 if not yet known).
func (s *FSGitStorage) currentConditions() BuildConditions {
	s.vecMu.Lock()
	c := s.vecCond
	dims := s.vecResolvedDims
	s.vecMu.Unlock()
	if dims == 0 {
		if cfg := s.currentVecConfig(); cfg != nil {
			dims = cfg.Dimensions
		}
	}
	c.Dimensions = dims
	return c
}

// currentExtraMeta returns the cached non-Create meta keys to write on store Create.
func (s *FSGitStorage) currentExtraMeta() map[string]string {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	out := make(map[string]string, len(s.vecExtraMeta))
	for k, v := range s.vecExtraMeta {
		out[k] = v
	}
	return out
}

// vecPassResult is what the sweep's last CONCLUDED pass over one project established:
// that a pass concluded at all, and how many of the project's documents its chunk index
// does not hold.
//
// The two are one fact and are kept in one place. `concluded` is the readiness the
// migration-degrade path has always asked about — "has this project's index finished
// building" — and `unindexed` is what that finish LEFT, which until 2026-09-02 nothing
// recorded and nothing could be told (item AJ: a build ended 112 embedded, 1 failed,
// ready=true, and the only signal was a WARN).
//
// `unindexed` is a count of DOCUMENTS THE INDEX DOES NOT HOLD, not of failures. On the
// pass X is about — three consecutive failures abort the project and it returns without
// reaching the rest — a failure count would say 3 for a project of which a hundred are
// missing. It is computed at the conclusion, from the working tree the sweep already
// walked and the paths the store already holds; see unindexedIn.
type vecPassResult struct {
	concluded bool
	unindexed int
	// neverReached is how many of this project's documents the pass NEVER LOOKED AT: it
	// ended early — the endpoint had stopped serving — and these are the names it had
	// not handed in when it did. Zero for every pass that considered every document.
	//
	// It is a SECOND COUNT beside unindexed and not a second spelling of it, because the
	// two are different quantities of different things and neither can be derived from
	// the other: a pass that finished over a corpus with two refused documents leaves
	// `unindexed 2, neverReached 0`, and a pass that stopped after four of 113 leaves
	// `unindexed 109, neverReached 106`. One number over both is what left a reader
	// unable to tell a SHORT index from one that STOPPED BEING BUILT
	// (progress/2026-09-08-what-the-sweep-stops-on.md §3, §5.4).
	//
	// A boolean *the pass stopped* was considered and rejected there: it asserts the
	// conclusion where a count states the fact, and it says nothing about the size of
	// what is unknown. The precedent for the pair is in this same struct — `concluded`
	// sits beside `unindexed` for the same reason — and at the door, where `Degraded`
	// sits beside `Unindexed`.
	//
	// A document that was handed in and whose vectors were still coming when the pass
	// stopped was REACHED, and is not counted here; it is counted in unindexed, which
	// the store does not hold it. That the work already dispatched for it is discarded
	// and counted nowhere is a separate defect, recorded in open.md and not this one.
	neverReached int
}

// vectorProjectReady reports whether a project's chunk index has completed its
// initial (re)build. Until then hybrid search degrades to exact + partial.
//
// It says the pass CONCLUDED, not that the index is whole: a pass that aborted after
// consecutive failures concludes too, since 2026-09-02, so that a waiter can return —
// and what it left behind is VectorUnindexed's answer, not this one's.
func (s *FSGitStorage) vectorProjectReady(namespace, projectName string) bool {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	defer s.vecStoreMu.Unlock()
	return s.vecPass[key].concluded
}

// VectorUnindexed reports how many of a project's documents its chunk index does not
// hold, as of the pass that last concluded — and whether any pass has concluded at all.
//
// `known` false is a project whose first build has not finished; the door reports that
// state as `degraded` with the still-building notice, which is a different sentence from
// "this index is short" and is deliberately not merged with it.
//
// It is READ here and derived nowhere else. A consumer counting a project's documents
// against the store's own paths to work this out would be the second derivation
// `manifest/never.md`'s *Shape* forbids.
func (s *FSGitStorage) VectorUnindexed(namespace, projectName string) (n int, known bool) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	defer s.vecStoreMu.Unlock()
	p := s.vecPass[key]
	return p.unindexed, p.concluded
}

// WaitVectorReady blocks until a project's chunk index build is OVER, and reports how many
// of the project's documents the index does not hold when it ends. Or until ctx ends.
//
// # It issues no request
//
// The wait a caller used to write for this polled SearchFilesHybrid every 200 ms until it
// stopped reporting Degraded, and that door runs the semantic derivation: it EMBEDS THE
// QUERY. So a readiness wait sent five embedding requests a second into the endpoint the
// build had just finished saturating, for as long as it lasted. This asks the store, which
// already knows, and sends nothing anywhere.
//
// # What "ready" is, and where it is set
//
// concludeVectorPass, at every exit of reconcileProjectVectors that is not a cancellation:
// after every file the sweep held has been written and the prune has run, AND at the abort
// after consecutive failures, AND at the model-mismatch discard. It is per PROJECT, and it
// is the precise answer to "is this project's index build over" — which is the question a
// caller waiting on a corpus build is asking.
//
// Until 2026-09-02 only the first of those three exits concluded, so a project whose sweep
// aborted could never become ready and this method could never return: item X, which cost
// two runs and a SIGQUIT, and which made every caller since carry its own derived backstop.
// The abort itself is untouched — three consecutive failures still stop a project — but a
// pass that stops now SAYS it stopped, and this returns.
//
// # It returns the shortfall, and that is on purpose
//
// nil alone would be progress-shaped: a caller reading "the wait returned" as "the index is
// whole" is exactly the fault this pair of items is about. So the fact comes back with the
// wait and the compiler puts it in front of every caller. What a caller does with it is the
// caller's: libbench refuses a corpus that is not the one its trial names; a searching
// caller proceeds, and the door tells its own reader (HybridSearchResult.Unindexed).
//
// An ERROR was declined for it. "The build is over" and "the index is whole" are two
// questions, and a wait that answered the second by failing would carry the shortfall in a
// second place — its error — as well as in the state it waited on.
//
// The sweep's COMPLETION COUNT (vecSweepsDone) is a different fact: it says a pass over
// EVERY project finished, so it is both too strong for one project (it waits on the others)
// and, on a store whose sweep is periodic, satisfiable by a later pass that had nothing to
// do with this corpus. The per-project flag is the one that answers the caller's question.
//
// # Ready is not "a search will not be degraded", and that difference is the point
//
// HybridSearchResult.Degraded carries FOUR conditions, and only one of them is this one:
// the query could not be embedded (no embedder, or an endpoint that refused), the index
// could not be read, and — the fourth — the project is not ready. A caller waiting for a
// build wants the fourth. Waiting on the other three is waiting for something a wait cannot
// fix: an unreachable embedder does not become reachable because a loop asked it 600 times,
// and asking is what wedged it. So this answers the sweep question, and it answers it
// without running a search.
//
// A SHORT INDEX is none of the four, and that is decided rather than assumed: the meaning
// derivation ran, over the index as it exists, so Degraded — which means a derivation did
// not run — would be false about it, and the three consumers that read Degraded would each
// be made wrong by the fold (the argument is at HybridSearchResult.Unindexed). It is the
// number this method returns, and it is carried beside Degraded rather than inside it.
//
// # It is woken, not polled
//
// The wait blocks on the vecProgress broadcast, which the sweep fires when it marks a
// project ready. There is no interval and no clock in it: the only bound is ctx, which is
// the caller's own.
func (s *FSGitStorage) WaitVectorReady(ctx context.Context, namespace, projectName string) (int, error) {
	for {
		// Capture the broadcast BEFORE reading the flag, so a flip that races this
		// check still delivers a wakeup on the channel this iteration holds.
		ch := s.vecProgressChan()
		if n, known := s.VectorUnindexed(namespace, projectName); known {
			return n, nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			_, _, embedded, failed, _, _ := s.VectorCounters()
			return 0, fmt.Errorf("vector index: %s/%s never became ready (%d embedded, %d failed to embed, %d sweep pass(es) completed): %w",
				namespace, projectName, embedded, failed, s.vecSweepsDone.Load(), ctx.Err())
		}
	}
}

// VectorProgress returns the current vector-progress broadcast channel: it closes once,
// the next time any vector counter changes, and a fresh one is installed for the wake
// after that. A caller outside this package that needs to wait on a COUNTER (not just
// the project-readiness flag WaitVectorReady answers) captures this before checking the
// counter it cares about, exactly as WaitVectorReady does internally, so a change that
// races the check still delivers a wakeup on the channel that call captured (open.md
// item AX — libbench's own waitEmbeddings polled VectorCounters every 200ms for lack of
// an exported way to be woken instead).
func (s *FSGitStorage) VectorProgress() <-chan struct{} {
	return s.vecProgressChan()
}

// concludeVectorPass records that a sweep pass over this project is OVER and what it left:
// how many of the project's documents the chunk index does not hold, and how many the pass
// never reached.
//
// It is the ONE place any of the three facts is written. Every exit of reconcileProjectVectors that is
// not a cancellation reaches it, so "the pass concluded" and "the pass finished everything"
// stop being the same statement — which is what let an aborted sweep leave a waiter with
// nothing to wait for (X) and a completed one report readiness over a corpus it knew was
// short (AJ).
func (s *FSGitStorage) concludeVectorPass(namespace, projectName string, unindexed, neverReached int) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	s.vecPass[key] = vecPassResult{concluded: true, unindexed: unindexed, neverReached: neverReached}
	s.vecStoreMu.Unlock()
}

// vectorNeverReached reads back what the last concluded pass never looked at.
//
// Its readers are the write path's recount — which re-establishes the shortfall outside a
// pass and must not overwrite what a pass established about its own reach — and the pins
// that assert the two counts are distinguishable. Both run on the vector worker's own
// goroutine or in a test that owns the store, so the read and the write around it are not
// concurrent with a pass.
func (s *FSGitStorage) vectorNeverReached(namespace, projectName string) int {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	defer s.vecStoreMu.Unlock()
	return s.vecPass[key].neverReached
}

// recordVerdict remembers that the endpoint answered about this document's content and
// its answer was not a vector. The document is not handed in again until its content
// changes.
//
// The hash is the SAME content hash the store keeps for a document it holds
// (PutFileChunks), so the skip this feeds is the skip the sweep already applies to an
// unchanged indexed file, applied to a file the index does not hold.
func (s *FSGitStorage) recordVerdict(namespace, projectName, rel string, hash []byte) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	byPath := s.vecVerdict[key]
	if byPath == nil {
		byPath = make(map[string]string)
		s.vecVerdict[key] = byPath
	}
	byPath[rel] = string(hash)
	s.vecStoreMu.Unlock()
}

// verdictStands reports whether the endpoint has already given its verdict on exactly
// this content of exactly this document.
func (s *FSGitStorage) verdictStands(namespace, projectName, rel string, hash []byte) bool {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	defer s.vecStoreMu.Unlock()
	got, ok := s.vecVerdict[key][rel]
	return ok && got == string(hash)
}

// forgetVerdict drops one document's verdict: it was written, or it left the corpus.
func (s *FSGitStorage) forgetVerdict(namespace, projectName, rel string) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	if byPath := s.vecVerdict[key]; byPath != nil {
		delete(byPath, rel)
	}
	s.vecStoreMu.Unlock()
}

// forgetVerdicts drops a project's whole verdict record. It is called wherever the
// project's STORE is discarded, because the record is only as good as the conditions the
// store was built under: a reconfiguration that changes the model, the provider, the
// bound or the schema makes every one of those answers an answer from a different
// endpoint, and re-embedding everything is what firstDiff already decided.
func (s *FSGitStorage) forgetVerdicts(namespace, projectName string) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	delete(s.vecVerdict, key)
	s.vecStoreMu.Unlock()
}

// clearVectorProjectReady forgets the last pass entirely: no pass has concluded for this
// project, so it is building again and its shortfall is not known rather than zero.
func (s *FSGitStorage) clearVectorProjectReady(namespace, projectName string) {
	key := projectKey(namespace, projectName)
	s.vecStoreMu.Lock()
	delete(s.vecPass, key)
	s.vecStoreMu.Unlock()
}

// transferVectorReady moves a project's chunk-index readiness from an old key to a
// new key on relocation (rename_project / move_project / rename_namespace), and
// removes the stale old-key entry (fix-index-delete-race §2). evictProjectHandles
// closes the store handles but intentionally does NOT touch vecReady; readiness is
// resolved here, at the relocation site, because only here are both keys known.
//
// Transfer (not clear) is correct because the .vector.db is relocated INTACT and its
// keys are project-relative paths that a project-level rename/move does not change —
// a store that was complete for the old key is complete for the new key. So if the
// project was ready before, hybrid at the new key is immediately full (no needless
// "still building" degrade); if it was mid-build, the new key stays unready and the
// next reconcile sets it. Either way the old-key entry is deleted, not left as
// harmless garbage.
func (s *FSGitStorage) transferVectorReady(oldNs, oldProj, newNs, newProj string) {
	oldKey := projectKey(oldNs, oldProj)
	newKey := projectKey(newNs, newProj)
	s.vecStoreMu.Lock()
	was, had := s.vecPass[oldKey], s.vecPass[oldKey].concluded
	delete(s.vecPass, oldKey)
	if had {
		// The shortfall moves with the readiness, for the same reason: the file is
		// relocated intact and its keys are project-relative, so a store that was
		// short by n for the old key is short by the same n for the new one.
		s.vecPass[newKey] = was
	}
	// So do the endpoint's verdicts, and for the same reason again: the documents are
	// the same documents under a new project key, and an endpoint that refused their
	// content refuses it under either name.
	if v, ok := s.vecVerdict[oldKey]; ok {
		delete(s.vecVerdict, oldKey)
		s.vecVerdict[newKey] = v
	}
	s.vecStoreMu.Unlock()
}

// underFileLock runs fn holding the lock of the file at rel, for what Shoka keeps about it.
func (s *FSGitStorage) underFileLock(ctx context.Context, namespace, projectName, rel string, fn func() error) error {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return err
	}
	full, _, err := relWithin(projectPath, rel)
	if err != nil {
		return err
	}
	return s.locks.Look(ctx, full, fn)
}

// workingTreeHas reports whether rel currently exists as a regular file in the
// project's working tree. The vector embed presence guard uses it so a queued embed
// can never resurrect a path removed since it was enqueued (fix-index-delete-race).
func (s *FSGitStorage) workingTreeHas(namespace, projectName, rel string) bool {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return false
	}
	full, _, err := relWithin(projectPath, rel)
	if err != nil {
		return false
	}
	info, err := os.Stat(full)
	return err == nil && !info.IsDir()
}

// VectorEmbedSkippedGone returns how many async embeds were skipped by the presence
// guard because the file had been removed before the embed ran (the delete/embed
// ordering-race guard firing).
func (s *FSGitStorage) VectorEmbedSkippedGone() int64 { return s.vecEmbedSkippedGone.Load() }

// discardAllVectorStores closes and removes all in-memory vector store handles.
// The on-disk files remain — they are rebuilt by the sweep when it detects the
// model mismatch.
//
// waits: wide, the close of the vector store of every project; because a change of model
// discards them all and the call answers once they are closed.
func (s *FSGitStorage) discardAllVectorStores() {
	s.vecStoreMu.Lock()
	s.vecDiscards++
	discarded := s.vecStores
	s.vecStores = make(map[string]*vectorindex.Store)
	closing := make(map[string]chan struct{}, len(discarded))
	for key := range discarded {
		closing[key] = make(chan struct{})
		s.vecClosing[key] = closing[key]
		// The endpoint's verdicts go with the stores they were recorded beside: this
		// runs on a MODEL CHANGE, and what one model would not embed says nothing
		// about what another will.
		delete(s.vecVerdict, key)
	}
	s.vecStoreMu.Unlock()
	// Each store is closed by itself: an opener of one project waits for that close and no
	// other.
	var closed sync.WaitGroup
	for key, st := range discarded {
		closed.Add(1)
		// pass: held at vector.discard
		go func(key string, st *vectorindex.Store, done chan struct{}) {
			defer closed.Done()
			ns, proj := splitProjectKeyLocal(key)
			s.step("vector.discard", ns, proj, key)
			if st != nil {
				_ = st.Close()
			}
			s.vecStoreMu.Lock()
			if s.vecClosing[key] == done {
				delete(s.vecClosing, key)
			}
			s.vecStoreMu.Unlock()
			close(done)
		}(key, st, closing[key])
	}
	closed.Wait()
}

// VectorConfigured reports whether the vector index is active.
func (s *FSGitStorage) VectorConfigured() bool {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	return s.vecConfig != nil
}

// VectorStatusInfo is a read-only view of the LIVE vector-index configuration for
// status surfaces (Settings → Embedding). It reflects the config the vector
// worker is actually using — set at startup and swapped on config reload — so a
// status panel sourced from it can never drift from the running embedder.
type VectorStatusInfo struct {
	Configured bool
	Provider   string
	Model      string
	BaseURL    string
	// MaxBytes is the DERIVED request width the worker embeds at: the largest text one
	// embedding request carries, from the ladder in vectorbuild.go (the operator's
	// tokens, the endpoint's metadata, a published name, a probe, the resting width). It
	// is reported because it is derived rather than configured, so "how wide is an index
	// of this corpus" is otherwise only answerable by re-deriving it outside the store
	// and hoping the two agree. It is NOT a chunk bound: since 2026-09-06 a chunk is a
	// section or a paragraph whatever its length, and a chunk wider than this is
	// embedded as several indexes of its text (embedwindows.go). Until 2026-09-05 this
	// comment also said the number came from chars-per-token and a margin; it does not.
	MaxBytes int
	// ModelIdentity is the derived identity a stored vector belongs to — the same value
	// the BuildConditions comparison rebuilds an index on, including a local endpoint's
	// weights digest. It is reported for the same reason as MaxBytes: anything outside
	// the store that must decide "is this the same model" would otherwise re-derive it
	// and hope the two agree. Caching a vector against anything weaker than this is how
	// a stale vector survives a model change.
	ModelIdentity string
}

// VectorStatus returns the live vector-index configuration view under the lock.
// When the index is inactive (nil config: embedding disabled or an embedder
// build failed) it returns the zero value (Configured=false).
func (s *FSGitStorage) VectorStatus() VectorStatusInfo {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	if s.vecConfig == nil {
		return VectorStatusInfo{}
	}
	return VectorStatusInfo{
		Configured: true,
		Provider:   s.vecConfig.Provider,
		Model:      s.vecConfig.Model,
		BaseURL:    s.vecConfig.BaseURL,
		MaxBytes:   s.vecMaxBytes,

		ModelIdentity: s.vecCond.ModelIdentity,
	}
}

// A project's vector store is opened, replaced and closed under that project's own opening lock
// (vecOpen), as its catalog is. vecStoreMu guards only the maps. A discard of every store takes
// them all out of the map at once, so that none of them is handed out again, and closes each on
// its own: vecClosing is what an opener of the same project waits on.

func (s *FSGitStorage) cachedVectorStore(key string) *vectorindex.Store {
	s.vecStoreMu.Lock()
	defer s.vecStoreMu.Unlock()
	return s.vecStores[key]
}

// lockVectorStore takes a project's opening lock, once a discard of its store has closed it.
//
// waits: own, the close of this project's store.
func (s *FSGitStorage) lockVectorStore(key string) (unlock func()) {
	unlock = s.vecOpen.lock(key)
	s.vecStoreMu.Lock()
	closing := s.vecClosing[key]
	s.vecStoreMu.Unlock()
	if closing != nil {
		<-closing
	}
	return unlock
}

// openedVectorStore returns a project's vector store, opening it with open if none is open. A
// discard that comes while it is being opened takes it too: it was opened under what has just
// been discarded.
func (s *FSGitStorage) openedVectorStore(key string, open func() (*vectorindex.Store, error)) (*vectorindex.Store, error) {
	if st := s.cachedVectorStore(key); st != nil {
		return st, nil
	}
	unlock := s.lockVectorStore(key)
	defer unlock()
	for {
		s.vecStoreMu.Lock()
		st, discards := s.vecStores[key], s.vecDiscards
		s.vecStoreMu.Unlock()
		if st != nil {
			return st, nil
		}
		st, err := open()
		if err != nil {
			return nil, err
		}
		s.vecStoreMu.Lock()
		if s.vecDiscards == discards {
			s.vecStores[key] = st
			s.vecStoreMu.Unlock()
			return st, nil
		}
		s.vecStoreMu.Unlock()
		_ = st.Close()
	}
}

// vectorForRead returns the open vector store for a project without ever creating
// one. Returns nil if no store is registered and none can be opened, or if the
// model/dimensions don't match the current config (triggering a rebuild).
func (s *FSGitStorage) vectorForRead(namespace, projectName string) *vectorindex.Store {
	st, err := s.openedVectorStore(projectKey(namespace, projectName), func() (*vectorindex.Store, error) {
		st, err := vectorindex.Open(s.vectorPath(namespace, projectName))
		if errors.Is(err, vectorindex.ErrSchemaMismatch) {
			// The one refusal Open makes on a CONDITION rather than on damage, and the
			// one the sweep's discard cannot name for itself: the store never opened,
			// so there is nothing to read its conditions from. It is named here, once
			// per open attempt, with the stored version read straight off the file.
			s.log().Warn("vector index rebuild: build condition changed",
				"field", "schema_version",
				"old", vectorindex.StoredSchemaVersion(s.vectorPath(namespace, projectName)),
				"new", vectorindex.CurrentSchemaVersion,
				"namespace", namespace, "project", projectName)
		}
		return st, err
	})
	if err != nil {
		return nil
	}
	return st
}

// vectorFor returns the open vector store for a project, opening or creating it
// on demand. Returns an error if the store cannot be opened/created, or if the
// model/dimensions have changed (the caller should rebuild).
func (s *FSGitStorage) vectorFor(namespace, projectName string) (*vectorindex.Store, error) {
	return s.openedVectorStore(projectKey(namespace, projectName), func() (*vectorindex.Store, error) {
		p := s.vectorPath(namespace, projectName)
		st, err := vectorindex.Open(p)
		if !errors.Is(err, vectorindex.ErrNotFound) {
			return st, err
		}
		cfg := s.currentVecConfig()
		if cfg == nil {
			return nil, errVectorNotConfigured
		}
		dims := cfg.Dimensions
		if dims == 0 {
			dims = s.vecResolvedDims
		}
		if dims == 0 {
			return nil, fmt.Errorf("vectorindex: dimensions not yet resolved")
		}
		st, err = vectorindex.Create(p, namespace, projectName, cfg.Model, dims)
		if err != nil {
			return nil, err
		}
		// Record the non-Create BuildConditions (identity, chunker version,
		// max_bytes, …) so the next open can detect a process change.
		if merr := st.PutMeta(s.currentExtraMeta()); merr != nil {
			_ = st.Close()
			return nil, merr
		}
		return st, nil
	})
}

// registerVectorStore records an already-open vector store handle.
func (s *FSGitStorage) registerVectorStore(namespace, projectName string, st *vectorindex.Store) {
	key := projectKey(namespace, projectName)
	unlock := s.lockVectorStore(key)
	defer unlock()
	s.vecStoreMu.Lock()
	old := s.vecStores[key]
	s.vecStores[key] = st
	s.vecStoreMu.Unlock()
	if old != nil && old != st {
		_ = old.Close()
	}
}

// closeVectorStore closes a project's vector store, if one is open.
func (s *FSGitStorage) closeVectorStore(key string) {
	unlock := s.lockVectorStore(key)
	defer unlock()
	s.vecStoreMu.Lock()
	old := s.vecStores[key]
	delete(s.vecStores, key)
	s.vecStoreMu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			s.log().Warn("vector index close failed", "project", key, "err", err)
		}
	}
}

// removeVectorFile deletes a project's on-disk vector DB and drops any registered
// handle. Used by the sweep to discard a stale/corrupt store before recreating.
func (s *FSGitStorage) removeVectorFile(namespace, projectName string) {
	key := projectKey(namespace, projectName)
	s.closeVectorStore(key)
	s.vecStoreMu.Lock()
	// Every discard reaches here — a changed build condition, an unreadable store, a
	// model mismatch — and the endpoint's verdicts are discarded with it. That is what
	// invalidates the record: it is only as good as the conditions the answers were
	// given under, and firstDiff has already decided that a change to any of them
	// re-embeds everything.
	delete(s.vecVerdict, key)
	s.vecStoreMu.Unlock()
	if err := os.Remove(s.vectorPath(namespace, projectName)); err != nil && !os.IsNotExist(err) {
		s.log().Warn("vector index file remove failed",
			"namespace", namespace, "project", projectName, "err", err)
	}
}

// vectorDelete removes a path from the vector index. Synchronous and best-effort
// (no API call needed for a delete — just a bbolt key removal).
func (s *FSGitStorage) vectorDelete(namespace, projectName, rel string) {
	if !s.VectorConfigured() {
		return
	}
	// The document is gone from the working tree, so any verdict the endpoint gave on
	// its content is about a document this project no longer has.
	s.forgetVerdict(namespace, projectName, rel)
	st := s.vectorForRead(namespace, projectName)
	if st == nil {
		return
	}
	if err := st.DeleteFile(rel); err != nil {
		s.log().Warn("vector index delete failed",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		s.vecUpdateFailedDelete.Add(1)
	}
}

// vectorEnqueue queues a file for background vectorization. Non-blocking: if the
// channel is full the item is dropped (the sweep catches it later).
func (s *FSGitStorage) vectorEnqueue(namespace, projectName, rel string, content []byte) {
	if !s.VectorConfigured() {
		return
	}
	item := vectorWorkItem{
		namespace: namespace,
		project:   projectName,
		path:      rel,
		content:   content,
	}
	select {
	case s.vecQueue <- item:
		s.vecEnqueued.Add(1)
	default:
		s.vecDropped.Add(1)
	}
}

// currentVecConfig returns the current vector config under the lock.
func (s *FSGitStorage) currentVecConfig() *VectorIndexConfig {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	return s.vecConfig
}

// VectorCounters returns the vector index observability counters.
func (s *FSGitStorage) VectorCounters() (enqueued, dropped, embedded, failedEmbed, failedDelete, rebuilds int64) {
	return s.vecEnqueued.Load(),
		s.vecDropped.Load(),
		s.vecEmbedded.Load(),
		s.vecFailedEmbed.Load(),
		s.vecUpdateFailedDelete.Load(),
		s.vecRebuilds.Load()
}

// VectorSweepRuns returns the number of vector reconcile passes.
func (s *FSGitStorage) VectorSweepRuns() int64 { return s.vecSweepRuns.Load() }

// VectorSweepAborts returns the number of project passes that ENDED EARLY because the
// endpoint had stopped serving — the sweep asked the role's door and it said so.
//
// Until 2026-09-08 it counted a different thing: a pass abandoned after three consecutive
// files failed, whatever they failed of. Five kinds of failure of four different kinds of
// cause reached that count — the endpoint's health, the operator's configuration, one
// document's content, and the project's own store — and stopping was the right response
// to exactly one of them (progress/2026-09-08-what-the-sweep-stops-on.md §1.2).
func (s *FSGitStorage) VectorSweepAborts() int64 { return s.vecSweepAborts.Load() }

// notifyVecProgress broadcasts that a vector worker counter changed: it closes
// the current progress channel (waking every waiter) and installs a fresh one.
// See the vecProgress field doc on FSGitStorage. Lock-guarded and cheap; called
// on the worker goroutine after each observable counter mutation.
func (s *FSGitStorage) notifyVecProgress() {
	s.vecProgressMu.Lock()
	close(s.vecProgressCh)
	s.vecProgressCh = make(chan struct{})
	s.vecProgressMu.Unlock()
}

// vecProgressChan returns the current progress channel to block on. A waiter
// MUST capture this before reading the counter it waits on, so a change that
// races the check still delivers a wakeup on the captured channel.
func (s *FSGitStorage) vecProgressChan() <-chan struct{} {
	s.vecProgressMu.Lock()
	ch := s.vecProgressCh
	s.vecProgressMu.Unlock()
	return ch
}

// VectorProjectCount returns the number of projects that currently have an open
// or openable vector index (used by the UI status display).
func (s *FSGitStorage) VectorProjectCount() int {
	s.vecStoreMu.Lock()
	n := len(s.vecStores)
	s.vecStoreMu.Unlock()
	return n
}

// contentHash is the per-file content hash stored in filemeta for staleness
// detection (a changed FILE). It is distinct from BuildConditions (a changed
// PROCESS); see design-vector-invalidation §4.
func contentHash(content []byte) []byte {
	h := sha256.Sum256(content)
	return h[:]
}

// vectorPending is one file between the dispatcher and the store: its chunks handed in,
// its vectors not yet written. The sweep holds one per file it has submitted and writes
// each when its vectors are in — see reconcileProjectVectors — so that the endpoint has
// the next file's request while it answers this one's.
//
// There are two ways for it to hold vectors. Behind an llm.Dispatcher the chunk texts were
// submitted in batches of vectorEmbedBatch and `handles` holds one handle per batch, not
// yet resolved; behind any other embedder they were embedded synchronously at submit time
// and `vecs`/`err` carry what came back. The write does not know which: it asks the
// pending for its vectors, and that is where a dispatcher's handles are resolved.
type vectorPending struct {
	rel     string
	content []byte
	chunks  []chunking.Chunk
	cfg     *VectorIndexConfig
	// layout is how each chunk was cut into windows for the embedder, one window set
	// per chunk in chunk order, and texts is what was sent — one per window, across
	// every chunk (chunkWindows). At the derived width every chunk is one window, so
	// texts is the chunks' own texts; the vectors that come back map to layout by
	// position either way.
	layout [][]chunking.IndexSpan
	texts  []string

	dispatched bool
	handles    []llm.Pending
	vecs       []*vector.EvaluationVector
	err        error
}

// ready reports whether every vector is in, without waiting for any. A pending that was
// embedded synchronously is always ready.
func (p *vectorPending) ready() bool {
	for _, h := range p.handles {
		select {
		case <-h.Done():
		default:
			return false
		}
	}
	return true
}

// vectors waits for and joins the file's vectors, one per window in text order.
func (p *vectorPending) vectors(ctx context.Context) ([]*vector.EvaluationVector, error) {
	if !p.dispatched {
		return p.vecs, p.err
	}
	out := make([]*vector.EvaluationVector, 0, len(p.texts))
	for _, h := range p.handles {
		vs, err := h.Resolve(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, vs...)
	}
	if len(out) != len(p.texts) {
		return nil, fmt.Errorf("vectorindex: embedder returned %d vectors for %d windows", len(out), len(p.texts))
	}
	return out, nil
}

// vectorEmbed splits a file into heading-level chunks, embeds each chunk, and
// atomically stores the file's chunk set (with its content hash) in the vector
// index. Called by the background worker for one file at a time (the write path's
// queue). Returns the resolved dimensions.
//
// It is vectorSubmit followed by vectorWrite with nothing between them: the file is
// handed in and written before the next is looked at. The sweep uses the two halves
// directly, with other files' submissions between them.
func (s *FSGitStorage) vectorEmbed(ctx context.Context, namespace, projectName, rel string, content []byte) (int, error) {
	p, err := s.vectorSubmit(ctx, namespace, projectName, rel, content)
	if p == nil {
		return 0, err
	}
	return s.vectorWrite(ctx, namespace, projectName, p)
}

// vectorSubmit is the first half of vectorEmbed: the presence guard, the split into
// chunks, and the hand-in. Behind an llm.Dispatcher it returns as soon as the queue has
// taken the file's requests — the vectors are still to come, and the caller goes on to
// the next file. Behind any other embedder it embeds here and returns with the vectors.
//
// A nil pending with a nil error is a file that was gone from the working tree: skipped,
// counted, and nothing to write. A nil pending with an error is a file that could not be
// handed in at all.
//
// Chunk size is bounded by the CONFIGURED embedder's derived maxBytes, so no chunk
// is ever silently truncated; a chunk that still exceeds it (a mis-set bound) is
// WARNed rather than silently stored partial — the no-truncation backstop.
func (s *FSGitStorage) vectorSubmit(ctx context.Context, namespace, projectName, rel string, content []byte) (*vectorPending, error) {
	// Presence guard (delete/embed ordering race — fix-index-delete-race §1). The
	// vector embed is asynchronous, so an embed enqueued by an earlier write can run
	// AFTER a later delete_file (or move_file's source removal) whose synchronous
	// vectorDelete removed nothing (the file was not yet embedded). Without this,
	// that stale embed re-inserts the path and hybrid returns a phantom semantic hit
	// for a file read_file 404s. If the path is gone from the working tree, drop any
	// chunks for it and skip — the working tree is authoritative for existence. This
	// covers BOTH the delete and move-source variants of the race (same code path).
	if !s.workingTreeHas(namespace, projectName, rel) {
		s.vectorDelete(namespace, projectName, rel)
		s.vecEmbedSkippedGone.Add(1)
		s.notifyVecProgress()
		return nil, nil
	}
	cfg := s.currentVecConfig()
	if cfg == nil {
		s.notifyVecProgress()
		return nil, errVectorNotConfigured
	}
	maxBytes := s.vectorMaxBytes()
	// The splitter's entry recognises the file's format by its extension — the ONE
	// place a format is recognised — and divides by that rule: Markdown at its
	// sections, JSON at its members, YAML at its elements (chunking.Split). The width
	// is the request width, which the structured rules descend by; nothing here or
	// after here knows which rule made a chunk.
	chunks := chunking.Split(rel, string(content), maxBytes)

	// What is SENT, per chunk: its indexes at the request width — whole sentences packed
	// to the width, one repeated at each join (chunking.Indexes) — so a chunk wider than a
	// request is several texts here and one under it is one. The rule is the same one a
	// narrower width applies (embedwindows.go); nothing branches on whether a chunk fits.
	layout, texts := chunkWindows(chunks, maxBytes)
	// The backstop. Until 2026-09-06 this WARNed on a CHUNK over the width, which the
	// splitter then guaranteed never to make; a chunk is not sized to a request any more,
	// so the predicate moved to what is sent. An index exceeds the width only where a
	// single rune is wider than it (chunking.Indexes never cuts a rune), so this names a
	// misconfigured bound and nothing else. (a-chunk-is-a-paragraph §2.1 offered
	// re-predicating or removing it; re-predicated, so the operator keeps the line.)
	for _, text := range texts {
		if maxBytes > 0 && len(text) > maxBytes {
			s.log().Warn("vector: an index exceeds the request width; embedder may truncate it",
				"namespace", namespace, "project", projectName, "path", rel,
				"index_bytes", len(text), "max_bytes", maxBytes)
		}
	}
	p := &vectorPending{rel: rel, content: content, chunks: chunks, cfg: cfg, layout: layout, texts: texts}
	if d, ok := cfg.Embedder.(llm.Dispatcher); ok {
		p.dispatched = true
		p.handles = submitTexts(ctx, d, texts)
		return p, nil
	}
	p.vecs, p.err = s.embedTexts(ctx, cfg, texts)
	return p, nil
}

// vectorWrite is the second half of vectorEmbed: the file's vectors — waited for here, if
// they were dispatched — become stored chunks, the model is checked, the presence guard is
// asked again, and the file's chunk set is written in one transaction. Every counter a
// caller can observe is incremented here or in vectorSubmit, exactly one per file, and the
// progress broadcast follows so waiters wake deterministically.
func (s *FSGitStorage) vectorWrite(ctx context.Context, namespace, projectName string, p *vectorPending) (int, error) {
	defer s.notifyVecProgress()
	rel, content, chunks, cfg, layout := p.rel, p.content, p.chunks, p.cfg, p.layout
	vecs, err := p.vectors(ctx)
	if err != nil {
		// A request came back an error instead of a vector. That is the whole trigger:
		// the width this file was embedded at may be wrong for this backend, so the SAME
		// chunks are embedded again as narrower windows, a bounded number of times
		// (embedNarrowed). Nothing here reads the refusal to decide whether to try — a
		// refusal that is not about size costs those attempts and then fails as it
		// always did, carrying the endpoint's own error.
		narrowLayout, narrowVecs, nerr := s.embedNarrowed(ctx, cfg, chunks, err)
		// The refusal named the endpoint's own context. That is a fact about the
		// ENDPOINT, not about this file, so it becomes the bound and the next file is
		// cut at it — which is the difference between paying one refusal per bound and
		// paying one per document, for ever. It is read AFTER the narrowing so that the
		// rescue of THIS file is byte-for-byte what it was: the width embedNarrowed
		// starts from is the bound the file was embedded at, unchanged.
		//
		// Both errors are offered because they are two chances at the same number: the
		// first refusal came back from a batch, and the last one embedNarrowed carries
		// came back from a single attributed text. Adoption only descends, so offering
		// the same number twice does nothing twice.
		s.adoptStatedInputLimit(err)
		if nerr != nil {
			s.adoptStatedInputLimit(nerr)
			s.vecFailedEmbed.Add(1)
			// Which of the two classes this is decides whether the document is ever
			// handed in again unchanged, and the reading is ASKED rather than
			// repeated here: llm.Served answers whether the endpoint gave a verdict
			// on this request or never served it. A verdict is remembered by content
			// — the same request would get the same answer, so paying the derived
			// width and three narrowing attempts for it every five minutes buys
			// nothing. A request that was NOT SERVED is remembered by nothing and the
			// next pass hands it in again, exactly as before 2026-09-08.
			//
			// DECIDED, 2026-09-12 (open.md item EY): a 5xx is never treated as a
			// verdict, even on the one endpoint observed to misuse it for "your
			// input is too large" (`byStatus`, `pkg/librarian/llm/service.go`).
			// Reading the response BODY to tell that shape apart from a genuine
			// server failure is exactly what embedNarrowed's own comment refuses —
			// "a rule whose correctness nobody can check is a rule that is wrong
			// silently" — and this endpoint's narrowing already succeeds before a
			// verdict would ever be needed for it, so the gap costs nothing here.
			// llm.Served's reading stays as it is: a 5xx means the endpoint failed
			// to serve, never that it decided.
			if llm.Served(nerr) {
				s.recordVerdict(namespace, projectName, rel, contentHash(content))
			}
			return 0, nerr
		}
		layout, vecs = narrowLayout, narrowVecs
	}
	dims := 0
	cvs := make([]document.Chunk, 0, len(chunks))
	// One reference for the one file this call indexes; every chunk below shares it.
	file := document.NewFileRef(rel)
	next := 0 // the next vector in vecs, which is one per window in layout order
	for i, ch := range chunks {
		// The chunk's windows: each vector with where, within the chunk's SOURCE span,
		// the text it is of begins. On the ordinary path that is one window at 0.
		windows := make([]document.Window, len(layout[i]))
		for j, w := range layout[i] {
			off, length := sourceWindow(ch, w)
			windows[j] = document.Window{Offset: off, Length: length, Vec: vecs[next]}
			next++
		}
		dims = windows[0].Vec.Width()
		s.vecDimOnce.Do(func() { s.vecResolvedDims = dims })
		// Both spans, straight from the splitter. The byte span is what a search
		// resolves a lexical position against; the line span is what a result
		// reports. Neither is derived from the other here — deriving one would
		// mean reading the document, which is the read the byte-span change exists
		// to remove. Each vector arrives with its norm settled by the embedder, and
		// the store will write all of it.
		sc, scErr := document.NewStoredChunk(file, ch.Ordinal, document.Span{
			StartLine: ch.StartLine,
			EndLine:   ch.EndLine,
			StartByte: ch.StartByte,
			EndByte:   ch.EndByte,
		}, windows, "", ch.Closed)
		if scErr != nil {
			s.vecFailedEmbed.Add(1)
			// A span the store refuses is a fact about THIS document's content and
			// nothing else: the vectors came back, and the chunk they are of will be
			// refused identically for as long as the file says what it says. It is
			// remembered like a verdict — the endpoint is not asked about it, because
			// the endpoint is not what refused it.
			s.recordVerdict(namespace, projectName, rel, contentHash(content))
			return dims, fmt.Errorf("vectorindex: chunk %d of %q: %w", ch.Ordinal, rel, scErr)
		}
		cvs = append(cvs, sc)
	}

	st, stErr := s.vectorFor(namespace, projectName)
	if stErr != nil {
		s.vecFailedEmbed.Add(1)
		return dims, stErr
	}
	if dims > 0 {
		if err := st.CheckModel(cfg.Model, dims); err != nil {
			s.vecFailedEmbed.Add(1)
			return dims, err
		}
	}
	// The embed above may have taken long, and a delete or a move may have removed the file
	// meanwhile. Whether it is there and the write of the store are one under the file's lock,
	// which a delete holds while it removes the file and its chunks.
	gone := false
	if err := s.underFileLock(ctx, namespace, projectName, rel, func() error {
		if !s.workingTreeHas(namespace, projectName, rel) {
			gone = true
			s.vectorDelete(namespace, projectName, rel)
			return nil
		}
		s.step("vector.put", namespace, projectName, rel)
		return st.PutFileChunks(rel, contentHash(content), cvs)
	}); err != nil {
		s.vecFailedEmbed.Add(1)
		return dims, err
	}
	if gone {
		s.vecEmbedSkippedGone.Add(1)
		return dims, nil
	}
	// It is in the index, so whatever the endpoint once said about it is spent: the
	// hash the store now holds is what decides whether it is handed in again.
	s.forgetVerdict(namespace, projectName, rel)
	s.vecEmbedded.Add(1)
	return dims, nil
}

// submitTexts hands a file's window texts to the dispatcher in batches of
// vectorEmbedBatch — the same split embedTexts makes, so what travels in one request is
// unchanged; what changes is that this returns with the requests taken and not yet
// answered. Behind a provider without the array input the dispatcher sends one request
// per text, which is what embedTexts's fallback sends too.
func submitTexts(ctx context.Context, d llm.Dispatcher, texts []string) []llm.Pending {
	handles := make([]llm.Pending, 0, (len(texts)+vectorEmbedBatch-1)/vectorEmbedBatch)
	for start := 0; start < len(texts); start += vectorEmbedBatch {
		end := min(start+vectorEmbedBatch, len(texts))
		handles = append(handles, d.Submit(ctx, texts[start:end]))
	}
	return handles
}

// vectorEmbedBatch is how many texts — windows, one per chunk on the ordinary path —
// travel in one embeddings request.
//
// It is a bound, not a target. Measured against this environment's ollama +
// nomic-embed-text on a 1000-document corpus's own chunk texts, throughput rises from 7.4
// chunks/s at one-per-request to 9.2 at eight and 9.4 at sixteen, and stops there — the
// backend serialises the work whatever shape it arrives in, so past this point batching
// buys nothing and only makes the payload larger. Sixteen keeps a request bounded
// (16 × the derived max_bytes) for a file with an unusual number of chunks, while taking
// essentially all of the available gain.
const vectorEmbedBatch = 16

// embedTexts embeds a file's window texts and returns one vector per text, in order.
//
// It uses the embeddings endpoint's array input when the configured embedder offers it,
// and falls back to one request per text otherwise. The two paths are interchangeable by
// construction: the SAME texts are sent in the SAME order either way, and the vectors
// that come back are byte-identical (TestEmbedBatch_MatchesSingle pins that against a
// live embedder). Batching changes what the transport carries, not what is indexed.
func (s *FSGitStorage) embedTexts(ctx context.Context, cfg *VectorIndexConfig, texts []string) ([]*vector.EvaluationVector, error) {
	out := make([]*vector.EvaluationVector, len(texts))
	batcher, canBatch := cfg.Embedder.(llm.BatchEmbedder)
	if !canBatch {
		for i, text := range texts {
			vec, err := cfg.Embedder.Embed(ctx, text)
			if err != nil {
				return nil, err
			}
			out[i] = vec
		}
		return out, nil
	}
	for start := 0; start < len(texts); start += vectorEmbedBatch {
		end := min(start+vectorEmbedBatch, len(texts))
		vecs, err := batcher.EmbedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		if len(vecs) != end-start {
			return nil, fmt.Errorf("vectorindex: embedder returned %d vectors for %d windows", len(vecs), end-start)
		}
		copy(out[start:end], vecs)
	}
	return out, nil
}

// vectorNarrowAttempts bounds how many times one file is re-embedded, at a narrower
// window, against an endpoint that keeps refusing it.
//
// It is not a tuning constant and it is not measured. Each attempt is at most half the
// width of the last (embedNarrowed's width rule), so three of them reach an EIGHTH of the
// bound the file was chunked at — which is the depth `llm.inputProbeAttempts` reaches at
// construction time, arrived at there by the same argument and repeated here because the
// two paths are now the same move at two moments: an eighth of a chunk bound is below a
// paragraph, and an endpoint that refuses that is refusing everything rather than stating
// a bound to narrow to.
//
// A file still refused after three fails exactly as it did before this existed, carrying
// the last refusal the endpoint gave.
const vectorNarrowAttempts = 3

// narrowedWidth is the next window width to try, from the width that was just refused and
// whatever that refusal happened to state.
//
// # Halving is the rule; a stated limit is only a shortcut
//
// The default move is to HALVE, and it is argued the way embedwindows.go argues the
// stride rather than measured: nothing here knows how much narrower is enough, so the only
// rule that terminates without knowing is a constant factor, and a half is the largest
// factor at which every step is still a real narrowing. It is also the ratio the stride
// already uses against the width, and the one `llm.probeInputCapacity` already uses when a
// probe is refused without saying why — so an endpoint that says nothing is now narrowed
// against by the same rule at construction and per file.
//
// When the refusal DOES state the endpoint's own context (llm.InputTooLarge), the ratio it
// gives is used instead:
//
//	width' = len(refused text) × MaxTokens / PromptTokens × maxBytesSafetyMargin
//
// Every term on the right is either the endpoint's own statement about itself or the length
// of the exact text it was given, so a backend that answers structurally lands on the right
// width at the first retry instead of after two or three halvings. **It is an optimisation
// and it decides nothing**: a hint that is absent, or that would not narrow, falls to the
// halving. Nothing here reads a message, and no shape of refusal is required for a retry.
// maxBytesSafetyMargin discounts narrowedWidth's hinted width, and that is its ONE use.
//
// It stood in vectorbuild.go's constant block until 2026-09-05, applied to every rung of
// the input-bound ladder, where it discounted a conversion that no longer exists: the
// ladder reaches bytes by a ceiling now, and a percentage taken off an exact bound insures
// against nothing while costing every chunk.
//
// Here there IS something to absorb. The ratio below is MEASURED — the endpoint's own
// token count for the exact text it refused — and then EXTRAPOLATED to a shorter cut of
// that text, whose density is not the same. The margin is the error of that extrapolation,
// so it stays, and it stays next to the arithmetic it belongs to rather than beside
// conversions it no longer serves.
const maxBytesSafetyMargin = 0.9

func narrowedWidth(width int, hint *llm.InputTooLarge) int {
	if hint != nil && hint.PromptTokens > 0 && hint.MaxTokens > 0 {
		// The denominator. The refusal names a token count; the length of the text that
		// earned it is the caller's to know, and on the FIRST attempt it is not known —
		// the refusal came back from a batch, which counts one of its inputs without
		// saying which. The width the file was embedded at is then the largest that text
		// can have been, so it is used, and the estimate errs LARGE: it may not narrow
		// enough. Every attempt after the first is attributed exactly
		// (embedTextsAttributed), and a hint that does not narrow falls through.
		refused := hint.RefusedBytes
		if refused <= 0 {
			refused = width
		}
		hinted := int(float64(refused) * float64(hint.MaxTokens) / float64(hint.PromptTokens) * maxBytesSafetyMargin)
		if hinted > 0 && hinted < width {
			return hinted
		}
	}
	return width / 2
}

// embedNarrowed embeds ONE file's chunks again, as windows narrower than the bound the file
// was chunked at, for as long as vectorNarrowAttempts allows.
//
// # The chunks do not change
//
// Until 2026-09-02 this re-split the file at the narrower bound, so a refusal changed the
// chunk set — more rows, and every ordinal after the first re-split one moved. Now the
// chunks are the splitter's, unchanged, and what the narrower width changes is how each
// is EMBEDDED: as overlapping windows of its text (embedwindows.go), so the chunk stays
// one row carrying several vectors, and a passage inside it survives whole in some
// window rather than being cut where the narrower bound fell.
//
// # What triggers it is that a request came back an error instead of a vector
//
// Nothing else, and NOT the shape of the error. Until 2026-09-04 this ran only when
// `llm.InputLimitFrom` returned non-nil — a refusal carrying `n_prompt_tokens` and `n_ctx`,
// which is one backend's spelling of one of its two refusals — and a backend that refused
// any other way had the file DROPPED with no retry at any width. Measured: seven of sixty
// generated documents and one of a hundred and thirteen real ones, all refused with a
// message carrying no fields at all, none retried.
//
// **The deeper reason is that the parse could not be got right.** Two shapes have been
// measured from one backend, and no measurement establishes that they are its shapes: a
// version changes them, a build flag changes them, a proxy in front rewrites them. A rule
// whose correctness nobody can check is a rule that is wrong silently, and what it was
// silently wrong about was whether a document is searchable at all.
//
// `inputlimit.go`'s argument is untouched by this and still holds. Deriving a WIDTH from a
// number about a batch size would be deriving it from an answer to a different question,
// and nothing here does: a message with no usable fields yields no width, it yields a
// HALVING (narrowedWidth). Reading the refusal was allowed to decide whether to RETRY, and
// those were never the same decision.
//
// # What a refusal that is not about size costs
//
// The bounded attempts, and then the failure it always was. A credential error, a wrong
// model name, an endpoint that is down: three more requests per file, at a half, a quarter
// and an eighth of the bound, and then the endpoint's own last error — which still names
// the credential, the model or the dial. That is the price of not parsing. It is paid per
// file that failed, it is bounded, and it is stated rather than hidden.
//
// # It embeds one window per request
//
// Not for throughput — this path is the slow one by construction and it only runs for a
// file that has already been refused. It is so that a refusal which DOES state a count
// attributes it to ONE known text: a batch's refusal names a token count without saying
// which of sixteen inputs it counted, and a ratio computed against the wrong length is a
// width derived from nothing.
func (s *FSGitStorage) embedNarrowed(ctx context.Context, cfg *VectorIndexConfig, chunks []chunking.Chunk, cause error) ([][]chunking.IndexSpan, []*vector.EvaluationVector, error) {
	width := s.vectorMaxBytes()
	for attempt := 0; attempt < vectorNarrowAttempts; attempt++ {
		next := narrowedWidth(width, llm.InputLimitFrom(cause))
		if next <= 0 {
			// Nothing left to narrow: either the file was chunked at no bound at all,
			// or the halving has reached zero. Either way there is no width to try.
			return nil, nil, cause
		}
		width = next
		layout, texts := chunkWindows(chunks, width)
		vecs, err := s.embedTextsAttributed(ctx, cfg, texts)
		if err == nil {
			s.log().Info("vector index: a file the endpoint refused was embedded as windows at a narrower width",
				"width", width, "chunks", len(chunks), "windows", len(texts), "attempt", attempt+1,
				"cause", cause)
			return layout, vecs, nil
		}
		cause = err
	}
	return nil, nil, cause
}

// embedTextsAttributed embeds texts ONE PER REQUEST and, on a refusal that states a
// limit, attaches the byte length of the exact text that was refused.
//
// That length is the one thing the endpoint cannot tell a caller and the caller always
// knows, and without it the ratio in embedNarrowed has no denominator.
func (s *FSGitStorage) embedTextsAttributed(ctx context.Context, cfg *VectorIndexConfig, texts []string) ([]*vector.EvaluationVector, error) {
	out := make([]*vector.EvaluationVector, len(texts))
	for i, text := range texts {
		vec, err := cfg.Embedder.Embed(ctx, text)
		if err != nil {
			if lim := llm.InputLimitFrom(err); lim != nil {
				return nil, &llm.InputTooLarge{
					PromptTokens: lim.PromptTokens,
					MaxTokens:    lim.MaxTokens,
					RefusedBytes: len(text),
					Err:          err,
				}
			}
			return nil, err
		}
		out[i] = vec
	}
	return out, nil
}

// VectorSearchResult is one per-file result from a vector similarity search: the
// file path, its best chunk's cosine score, and that chunk's line span (Snippet
// is filled by the caller from the span, e.g. hybrid search; the librarian's
// {Path, Similarity} contract is unaffected by the additive span fields).
type VectorSearchResult struct {
	Path       string
	Similarity float64
	StartLine  int
	EndLine    int
	Snippet    string
}

// VectorSearch embeds the query once and returns the top N files by BEST-CHUNK
// cosine similarity (per-file collapse over the chunk index). No file prefilter —
// scanning chunks directly and collapsing per file is what surfaces a document
// whose whole-file score is diluted. Returns nil (not error) when the vector index
// is not configured or the project has no store.
func (s *FSGitStorage) VectorSearch(ctx context.Context, namespace, projectName, query string, limit int) ([]VectorSearchResult, error) {
	log := s.log()
	cfg := s.currentVecConfig()
	if cfg == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	st := s.vectorForRead(namespace, projectName)
	if st == nil {
		return nil, nil
	}

	embedStart := time.Now()
	queryVec, err := cfg.Embedder.Embed(ctx, query)
	embedMs := time.Since(embedStart).Milliseconds()
	if err != nil {
		log.Debug("vector search: embed failed", slog.Int64("embed_ms", embedMs), slog.String("error", err.Error()))
		return nil, fmt.Errorf("vector search embed query: %w", err)
	}

	q, qerr := queryEmbedding(query, queryVec)
	if qerr != nil {
		log.Debug("vector search: query vector unusable", slog.String("error", qerr.Error()))
		return nil, fmt.Errorf("vector search: %w", qerr)
	}
	out, serr := s.vectorSearchChunks(st, q)
	if serr != nil {
		return nil, serr
	}
	// VectorSearch is the standalone tool, whose contract is a top-N. The ranking has
	// no bound of its own any more (see vectorSearchChunks), so the caller's is applied
	// here, where the caller's number is.
	if limit <= 0 {
		limit = 10
	}
	if len(out) > limit {
		out = out[:limit]
	}
	topSim := 0.0
	if len(out) > 0 {
		topSim = out[0].Similarity
	}
	log.Debug("vector search: results",
		slog.Int("files", len(out)),
		slog.Float64("top_similarity", topSim))
	return out, nil
}

// vectorSearchChunks scans every chunk in a store against an already-computed
// query vector and collapses to one result per file (its best-scoring chunk),
// sorted descending. No embedding — the query vector is reused across the
// per-exact-path scoring in hybrid search too.
//
// It holds no floor (2026-09-04, open.md H). It used to keep only files whose best
// score cleared a configured cosine, which discarded documents before the ranking
// saw them; where the meaning half stops is the caller's band now, read by the
// retrieval that streams this order (projectCorpus.Meanings). What this returns is the
// whole order.
//
// It takes no limit. "Closest" is an order over every stored part, so the scan is the
// whole store whatever a consumer wants; what a consumer wants is applied where the
// consumer is.
func (s *FSGitStorage) vectorSearchChunks(st *vectorindex.Store, query document.Query) ([]VectorSearchResult, error) {
	best := make(map[string]VectorSearchResult)
	err := st.ForEachChunk(func(c document.Chunk) {
		// A stored chunk arrives COMPLETE — its vectors and the norms that were settled
		// when they were embedded — or not at all: a record with no usable vector was
		// refused at decode, so there is nothing here to guard. The chunk is asked its
		// similarity to the question and answers with the best of its windows — one dot
		// product per window, and the maximum is the chunk's own; the judgement (a query
		// of a different width, or a query with no vector at all) lives inside the
		// chunk's Meets and yields NO similarity — the chunk is SKIPPED, never scored 0,
		// because 0 is a real cosine.
		_, sim, cerr := c.Meets(query.Vector())
		if cerr != nil {
			return
		}
		if b, ok := best[c.Key()]; !ok || sim > b.Similarity {
			span := c.Span()
			best[c.Key()] = VectorSearchResult{Path: c.Key(), Similarity: sim, StartLine: span.StartLine, EndLine: span.EndLine}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("vector search scan: %w", err)
	}
	results := make([]VectorSearchResult, 0, len(best))
	for _, r := range best {
		results = append(results, r)
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Similarity != results[j].Similarity {
			return results[i].Similarity > results[j].Similarity
		}
		return results[i].Path < results[j].Path // stable tiebreak
	})
	// No limit and no truncation. What "closest" means is an order over every stored
	// part, so the order exists once the scan is done; how many of it are wanted is the
	// consumer's business and is not asked here (see projectCorpus.Meanings).
	return results, nil
}

// pathChunkView is what ONE read of a path's chunk records yields. Both questions the
// search asks of those records are answered from the same read, because both used to
// need one and reading them twice would decode every one of the file's vectors twice.
type pathChunkView struct {
	// Best is the chunk that scores highest against the query — what the RESULT
	// reports as the file's similarity and its chunk span.
	Best      VectorSearchResult
	BestChunk document.Chunk
	// At is the chunk whose byte span CONTAINS the requested offset. It is what a
	// provisional chunk resolves to, and its vector is the one the converted lexical
	// candidate is ranked by.
	At document.Chunk
	// Found says the file has stored chunks at all; Resolved says one of them contains
	// the requested offset. They are separate because a file can have parts and still
	// not have one covering a given offset — a stale index over an edited document —
	// and that is exactly the case that must leave the ranking rather than be papered
	// over.
	Found    bool
	Resolved bool
	// Parts is every stored part of the file, in document order, each as Meets returned
	// it — its scores and its representative on it — or as it was read where the
	// question could not meet it. They are what the excerpt grows through: the winner's
	// neighbours are the adjacent indexes of these parts, and their scores are already
	// here because this same read measured them (document.Chunk.Excerpt). The chunks
	// were decoded regardless; what this keeps is the slice the decode made, instead of
	// dropping every part but the best after the loop.
	Parts []document.Chunk
}

// chunkVecsForPath reads a path's chunk records once and answers both questions.
//
// pos is the position to resolve — the lexical half's own provisional chunk for this
// path, read from its candidate — or the zero Chunk, which names nothing and means
// there is no position to resolve: the caller wants the best chunk only. A position
// is resolved by containment — StartLine <= at < EndLine over pos's line — which is
// the span the chunker recorded and the store kept, so no text is read and nothing is
// re-partitioned.
//
// The containment test is in LINES because the position is a line, on both sides and
// everywhere else: the write-side scan records the line a term first occurs on and the
// record holds each part's line span. Nothing converts anything, and nothing opens a
// document to find out — which is the property the byte span was introduced to buy, kept
// by making the two sides speak the same unit instead of by storing a second one.
func (s *FSGitStorage) chunkVecsForPath(st *vectorindex.Store, path string, query document.Query, pos document.Chunk) pathChunkView {
	chunks, err := st.FileChunks(path)
	if err != nil || len(chunks) == 0 {
		return pathChunkView{}
	}
	// An empty Key IS a chunk that names nothing — the same one fact the ranking's
	// admission reads, and the state every "no position here" caller passes.
	resolve, at := pos.Key() != "", pos.Span().StartLine
	out := pathChunkView{Best: VectorSearchResult{Path: path}, Parts: chunks}
	for i, c := range chunks {
		// The chunk's own answer to the question: the best of its windows, and the
		// chunk with the window that won as its representative and every window's
		// score kept. It is THAT chunk that is kept — in its place among the parts,
		// the one the ranking will compare by, the one whose window offset the answer
		// reports, and the one the excerpt grows from and through.
		met, sim, cerr := c.Meets(query.Vector())
		if cerr != nil {
			// Not comparable — a query of a different width, or none at all. Found
			// stays false, so the caller reports NO similarity rather than a
			// fabricated zero; the part stays as read, with no score, so no excerpt
			// enters it. (A stored chunk with no usable vector never gets here:
			// decode refused its record.)
			continue
		}
		chunks[i] = met
		span := met.Span()
		if !out.Found || sim > out.Best.Similarity {
			out.Best = VectorSearchResult{Path: path, Similarity: sim, StartLine: span.StartLine, EndLine: span.EndLine}
			out.BestChunk = met
			out.Found = true
		}
		if resolve && !out.Resolved && at >= span.StartLine && at < span.EndLine {
			out.At = met
			out.Resolved = true
		}
	}
	return out
}

// queryEmbedding names a freshly-embedded query as the search's Query, once per
// search: the question and what it embedded to, one value. Every comparison site
// takes this, and the one Cosine serves the scan, the per-path scoring and the
// admission through HasVector — a Query on one side, a stored Chunk on the other,
// nothing boxed.
//
// The VALIDATION happened where the vector was produced (vector.New, inside the
// embedder's answer), so the only thing left to judge here is an Embedder
// implementation returning (nil, nil) — which the interface permits and neither
// shipped implementation does, and which used to be a panic at first dereference.
//
// The old query CHUNK carried a literal path of "query" whose one stated purpose
// was log attribution — so a refusal could say which side failed. The Query carries
// the question itself; a log that wants to name the side prints the text it was
// actually asked.
func queryEmbedding(text string, v *vector.EvaluationVector) (document.Query, error) {
	if v == nil {
		return document.Query{}, fmt.Errorf("%w: the embedder returned no vector", vector.ErrNilVector)
	}
	return document.NewQuery(text, v)
}
