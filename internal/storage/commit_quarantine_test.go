package storage

// RETIRED 2026-12-04, three tests: TestCommitEntry_RepoAbsentReturnsPermanentSignal,
// TestWALWorker_RepoAbsentEntryQuarantinedToLostFound and
// TestWALWorker_RepoAbsentEntryQuarantinedOnBootReplay. They required a change whose repository
// was absent to be classed as one that can never commit, and to be moved to lost+found at once.
// The repository can be put back; an answered change is kept until then, and is given up only
// with the removal of its project. TestWorstCase_ARepositoryThatCannotBeWritten and the tests
// of stuck_test.go judge that.
