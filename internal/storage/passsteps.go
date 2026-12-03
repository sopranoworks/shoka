package storage

// A pass over many files, documents or projects says here where it is: at the start of each
// item's work, and inside any loop it runs within a transaction. The seam is how
// TestBackgroundPasses_ACallIsAnsweredWhileEveryPassIsHeld holds a pass mid-work; it is nil
// when serving.
func (s *FSGitStorage) step(stage, namespace, project, item string) {
	if hook := s.passStep.Load(); hook != nil {
		(*hook)(stage, namespace, project, item)
	}
}

// stepper is step for a loop that knows only its items.
func (s *FSGitStorage) stepper(stage, namespace, project string) func(string) {
	return func(item string) { s.step(stage, namespace, project, item) }
}

// each calls the optional per-item seam of a loop that is a plain function.
func each(step []func(string), item string) {
	for _, f := range step {
		f(item)
	}
}
