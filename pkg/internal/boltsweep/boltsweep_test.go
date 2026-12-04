package boltsweep

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

// A record being made when a watch begins, and one begun after, are both in the watch; one
// whose making was over before it is not, being there for the look to see.
func TestArrivals_AWatchHasWhatTheLookMayNotSee(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestArrivals_AWatchHasWhatTheLookMayNotSee")()
	var a Arrivals
	a.Making("over")()
	during := a.Making("during")
	w := a.Watch()
	defer w.End()
	during()
	a.Making("after")()
	assert.Equal(t, []string{"found", "during", "after"}, w.With([]string{"found"}))
}
