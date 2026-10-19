package librariansrc_test

// The file is NAMED `*_live_test.go` on purpose: that is the shape which, until 17423d39, let
// three tests that reach the configured backend run in the hermetic scope. The test below is
// the pin that a test placed here — calling a ladder head, named like the old ones — does not
// reach the backend under the hermetic scope. See hermeticrefusal_test.go for the parent.

import (
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestHermeticChildCallsALadderHead is a helper process, run only by
// TestALiveTestPlacedWhereTheOldNamingAdmittedItDoesNotReachTheBackendInTheHermeticScope. In an
// ordinary run it does nothing (the os.Getenv guard); the registry test treats a body that
// reads the environment as an operator opt-in and does not ask for a ladder row.
func TestHermeticChildCallsALadderHead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHermeticChildCallsALadderHead")()
	if os.Getenv(hermeticChildEnv) != "1" {
		return
	}
	gateBenchConfig(t) // the head; under the hermetic marker it must fail before anything else
}
