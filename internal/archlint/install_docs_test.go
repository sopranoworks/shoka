package archlint

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// goInstallServer is the one command of the pair that cannot work: the published module carries no
// compiled frontend, and the server embeds one.
var goInstallServer = regexp.MustCompile(`^\s*go install \S*sopranoworks/shoka/cmd/shoka@`)

// No document gives `go install` of the server as a command to run.
func TestNoDocumentSaysToGoInstallTheServer(t *testing.T) {
	root := moduleRoot(t)
	for _, name := range []string{"README.md", "docs/OPERATIONS.md"} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if goInstallServer.MatchString(line) {
				t.Errorf("%s:%d: %q fails (`pattern dist: no matching files found`): the server installs by the .deb or fuigo", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}
