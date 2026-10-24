package libbench

// countingWriter is a CorpusWriter that keeps what it was given in memory.
type countingWriter struct{ files map[string]string }

func (w *countingWriter) Write(p, c string) error {
	if w.files == nil {
		w.files = map[string]string{}
	}
	w.files[p] = c
	return nil
}

func (w *countingWriter) Count() int { return len(w.files) }
