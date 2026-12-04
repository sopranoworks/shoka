package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/sopranoworks/shoka/internal/storage/nsregistry"
)

// fix_links — the asynchronous, worker-driven link repair after a move (I3, the
// 2026-06-04 directive). It is the ONLY write-to-truth edge in the indexing line,
// so it is built so a broken index can only make it do LESS (truth-scan / skip),
// never something WRONG (miss or over-rewrite referrers).
//
// move_file stays a pure synchronous rename; fix_links runs later, off the
// request path. A move records the repair it owes (the registry's link repairs)
// and wakes the worker. For each file that referenced src the worker rewrites
// the link to point at dst as an ORDINARY if_match write through
// writeTransformed — read the referrer at its current etag E, rewrite via the
// idempotent rewriteLinks, write if_match=E. On an if_match conflict (the
// referrer changed meanwhile — an operator edit, or another move) it backs off,
// never clobbering a concurrent edit; the repair stays owed and is tried again
// at the next pass, as it is after a stop of the server.

// enqueueFixLinks records the repair a move owes and wakes the worker. It waits for no
// worker: a wake that finds one already pending is that one. nil-channel-safe for storage
// built without the worker.
func (s *FSGitStorage) enqueueFixLinks(namespace, projectName, src, dst string) {
	if s.fixLinksKicks == nil || s.nsReg == nil {
		return
	}
	if err := s.nsReg.AddLinkRepair(nsregistry.LinkRepair{Namespace: namespace, Project: projectName, Src: src, Dst: dst}); err != nil {
		// The one way a repair is lost: it could not be recorded.
		s.fixLinksDropped.Add(1)
		s.log().Error("fix_links: the repair a move owes could not be recorded; links to the old path are not repointed",
			"project", projectKey(namespace, projectName), "src", src, "dst", dst, "err", err)
		return
	}
	s.fixLinksEnqueued.Add(1)
	select {
	case s.fixLinksKicks <- struct{}{}:
	default:
	}
}

// repairLinks makes the repairs owed, oldest first, and strikes each that has been made. What
// could not be made stays owed.
func (s *FSGitStorage) repairLinks(ctx context.Context) {
	if s.nsReg == nil {
		return
	}
	owed, err := s.nsReg.LinkRepairs()
	if err != nil {
		s.log().Error("fix_links: read the repairs owed", "err", err)
		return
	}
	for _, l := range owed {
		if ctx.Err() != nil {
			return
		}
		if !s.fixLinks(ctx, l.Namespace, l.Project, l.Src, l.Dst) {
			continue
		}
		if err := s.nsReg.ClearLinkRepair(l); err != nil {
			s.log().Error("fix_links: strike a repair made",
				"project", projectKey(l.Namespace, l.Project), "src", l.Src, "dst", l.Dst, "err", err)
		}
	}
}

// fixLinks reconciles the inbound links of a single move src→dst, and reports whether
// nothing is owed any more. It is safe to run repeatedly: rewriteLinks is idempotent, so
// a referrer already pointing at dst is a no-op. Where src has a file again, its links
// point at what is there and are left.
func (s *FSGitStorage) fixLinks(ctx context.Context, namespace, projectName, src, dst string) (done bool) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return true // no project can have this name
	}
	if s.workingTreeHas(namespace, projectName, src) {
		return true
	}
	referrers, err := s.findReferrersForFix(namespace, projectName, projectPath, src, dst)
	if err != nil {
		s.log().Warn("fix_links: find referrers failed",
			"project", projectKey(namespace, projectName), "src", src, "dst", dst, "err", err)
		return false
	}
	done = true
	for _, ref := range referrers {
		// Never rewrite the moved file itself: src no longer exists, and dst's own
		// outbound links are deliberately left untouched (preserve git log --follow).
		// discoverReferrers already excludes both; the index path is filtered here.
		if ref == src || ref == dst {
			continue
		}
		s.step("fixlinks.referrer", namespace, projectName, ref)
		done = s.fixLinksRewriteReferrer(ctx, namespace, projectName, projectPath, ref, src, dst) && done
	}
	return done
}

// findReferrersForFix returns the files that reference src. When the index is
// healthy it is the reverse-link lookup (one bucket scan); otherwise it is the
// truth-scan over the working tree (discoverReferrers). A broken/absent/stale
// index therefore makes fix_links truth-scan — never rewrite from partial
// referrer knowledge — so a healthy lookup and a truth-scan repair identically
// (both are .md-only by construction).
func (s *FSGitStorage) findReferrersForFix(namespace, projectName, projectPath, src, dst string) ([]string, error) {
	if s.IndexHealthy(namespace, projectName) {
		if ix := s.indexForRead(namespace, projectName); ix != nil {
			s.fixLinksLookupIndex.Add(1)
			return ix.Referrers(src)
		}
	}
	s.fixLinksLookupTruthscan.Add(1)
	return s.discoverReferrers(projectPath, src, dst)
}

// fixLinksRewriteReferrer repairs one referrer's link to src, repointing it at
// dst, as an if_match write. It reads the referrer's current bytes (etag E) off
// the request path, skips when rewriteLinks finds nothing to change (idempotent
// no-op), and otherwise writes the rewrite back through writeTransformed with
// if_match=E. A VersionConflictError means the referrer changed between the read
// and the write — fix_links backs off rather than clobber the concurrent change. It
// reports whether this referrer is owed nothing more.
func (s *FSGitStorage) fixLinksRewriteReferrer(ctx context.Context, namespace, projectName, projectPath, ref, src, dst string) bool {
	full := filepath.Join(projectPath, filepath.FromSlash(ref))
	data, rerr := os.ReadFile(full)
	if rerr != nil {
		return errors.Is(rerr, os.ErrNotExist) // gone since discovery; any other failure is tried again
	}
	if _, n := rewriteLinks(data, ref, src, dst); n == 0 {
		return true // already correct / no longer references src — nothing to do
	}
	s.step("fixlinks.write", namespace, projectName, ref)
	expected := sha256Hex(data)
	_, werr := s.writeTransformed(ctx, "", namespace, projectName, ref, &expected, eitherWay, false, "",
		func(current []byte) ([]byte, error) {
			// if_match=expected guarantees current == data, so this re-rewrite under
			// the lock equals the one checked above; recomputing keeps the rewrite a
			// pure function of the locked bytes.
			out, _ := rewriteLinks(current, ref, src, dst)
			return out, nil
		})
	if werr == nil {
		s.fixLinksRewrites.Add(1)
		return true
	}
	var conflict *VersionConflictError
	if errors.As(werr, &conflict) {
		// Concurrent edit: do not retry tightly, do not force. The next pass
		// reconciles against the then-current bytes. Never clobbers.
		s.fixLinksConflicts.Add(1)
		return false
	}
	s.log().Warn("fix_links: rewrite referrer failed",
		"project", projectKey(namespace, projectName), "referrer", ref, "src", src, "dst", dst, "err", werr)
	return false
}

// FixLinksKickStats returns the cumulative count of repairs moves have recorded
// ("enqueued") and of those that could not be recorded ("dropped", and so lost), for
// shoka_fixlinks_kicks_total{outcome}.
func (s *FSGitStorage) FixLinksKickStats() (enqueued, dropped int64) {
	return s.fixLinksEnqueued.Load(), s.fixLinksDropped.Load()
}

// FixLinksWriteStats returns the cumulative count of successful referrer rewrites
// and if_match conflict back-offs the fix_links worker performed, for
// shoka_fixlinks_rewrites_total and shoka_fixlinks_conflicts_total. A conflict is a
// rewrite that hit a concurrent edit and backed off (never clobbering it).
func (s *FSGitStorage) FixLinksWriteStats() (rewrites, conflicts int64) {
	return s.fixLinksRewrites.Load(), s.fixLinksConflicts.Load()
}

// FixLinksReferrerLookups returns how many fix_links referrer lookups were answered
// by the reverse-link index versus the discoverReferrers truth-scan, for
// shoka_fixlinks_referrer_lookups_total{source}. A high truthscan share means the
// index was frequently unhealthy when a move's repair ran (the slow correct path).
func (s *FSGitStorage) FixLinksReferrerLookups() (index, truthscan int64) {
	return s.fixLinksLookupIndex.Load(), s.fixLinksLookupTruthscan.Load()
}
