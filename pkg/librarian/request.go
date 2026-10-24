package librarian

// Request is one question put to the search over a corpus rooted at Root, with Root's contents
// filtered by IgnorePatterns (".git/" is always added by the guard). Corpus is the data source;
// when nil it defaults to a filesystem corpus rooted at Root (the fixture/debug path). Products
// inject their own Corpus (e.g. the Shoka index-backed adapter).
type Request struct {
	Question       string
	Root           string
	IgnorePatterns []string
	Corpus         Corpus
}
