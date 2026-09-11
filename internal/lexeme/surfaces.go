package lexeme

import (
	_ "embed"
	"strings"
	"sync"
)

// closedClassData is the surface list, embedded rather than read from a path.
//
// No deployment names it, supplies it or replaces it. A dictionary path in a config file is
// one deployment's layout written into the product, and a per-deployment word list makes two
// deployments disagree about what a word is while both call the result "lexical".
//
//go:embed dict/closed-class.txt
var closedClassData string

// closedClass is the set the surfaces are matched against, built once per process.
//
// A map and not a scan: the lookup happens once per space-delimited run of every document
// that is written and of every question that is asked.
var closedClass = sync.OnceValue(func() map[string]struct{} {
	out := map[string]struct{}{}
	for _, line := range strings.Split(closedClassData, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		out[s] = struct{}{}
	}
	return out
})

// ordinarySurface is the rule for a run no analyser claimed: is this surface in the list.
//
// The surface and nothing else. There is no context, no neighbouring token and no syntax,
// because a list matches surfaces and that is all a list can do — see the file's own header
// for what that costs and why the cost is the right one.
func ordinarySurface(s string) bool {
	_, in := closedClass()[s]
	return in
}
