package livecfg

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/configload"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A mapping or a list where a duration goes is refused with the key named; it is not zero.
func TestDuration_AMappingIsNotZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDuration_AMappingIsNotZero")()
	for _, in := range []string{"request_timeout:\n  seconds: 90\n", "request_timeout: [90s]\n"} {
		var c struct {
			RequestTimeout duration `yaml:"request_timeout"`
		}
		err := configload.Decode([]byte(in), &c)
		if err == nil {
			t.Fatalf("%q loaded as %d", in, c.RequestTimeout)
		}
		if want := "key request_timeout"; !strings.Contains(err.Error(), want) {
			t.Errorf("%q: the refusal does not say %q: %v", in, want, err)
		}
	}
}
