package storage

// A change whose repository is absent is not classed as one that can never commit: the
// repository can be put back, so an answered change is kept until then, and is given up only
// with the removal of its project. TestWorstCase_ARepositoryThatCannotBeWritten and the tests
// of stuck_test.go judge that.
