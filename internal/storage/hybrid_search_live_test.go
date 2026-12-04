package storage

// RETIRED 2026-12-04: TestSearchFilesHybrid_LiveNomic.
//
// Its subject was one document of one live project, read out of a live Shoka data directory
// written here as a path and reached behind an environment variable. No test reads outside the
// repository, whatever gates it, and the repository's test configuration
// (internal/librariansrc/testdata) names endpoints and models, no store: without that corpus
// the question it asked does not exist. That a configured embedder makes a document reachable
// from a query sharing none of its words is TestSearch_SemanticMatch_Integration's
// (internal/librariansrc); what a hit's best chunk is, over a stand-in embedder, is judged by
// this package's chunk_offset_test.go. The test is in git history.
