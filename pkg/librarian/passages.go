package librarian

import "context"

// What semantic search returns for a question, with no model (2026-10-24).
//
// ask_the_librarian composes: a chat model searches, reads, and writes an answer. The
// question this answers is whether the composed answer is what helps, so the same tool can
// be configured to return what the SEARCH returns for the agent's query instead - the
// ranked rows, each as its excerpt with its marker and path, in rank order, as the search
// path already produces them (retrieval, the bonus ranking, the read cut) - and nothing the
// chat model generated.
//
// It is the search tool's own dispatch, called once with the question as the query. It is
// not a second search: the rows are the ones the loop's first search would have been handed,
// the first `autoReadCount` read places carry the document's excerpt (the read cut decides
// which), and the rest carry the snippet the ranking produced. It is NOT what a loop reads
// over many steps: a first version of this returned everything the loop accumulated and
// handed an agent 103k characters in a smoke run, the size of the loop's budget and not of
// a search result.

// Passage is one row of the search's result: the reference the machine would have written
// for it (marker, path, and whether the text is a read of the document or only the snippet
// the row was listed with), and the text.
type Passage struct {
	Reference
	Text string `json:"text"`
}

// SearchResult is what the search returned for a question.
type SearchResult struct {
	Passages []Passage
	// Unindexed is how many documents the meaning half of the search did not hold, as the
	// loop's trace reports it (IndexShortfall).
	Unindexed int
}

// Search runs the search once over the request's corpus, for the request's question, and returns
// its rows in rank order. No model is consulted: nothing here is generated.
func Search(ctx context.Context, req Request) (SearchResult, error) {
	guard := NewGuard(req.Root, req.IgnorePatterns)
	corpus := req.Corpus
	if corpus == nil {
		corpus = NewFSCorpus(req.Root)
	}
	rows, unindexed, err := searchRows(ctx, guard, corpus, req.Question, 0)
	if err != nil {
		return SearchResult{}, err
	}
	return SearchResult{Passages: rows, Unindexed: unindexed}, nil
}
