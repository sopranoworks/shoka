package llm

import (
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A caller has its answer only after the pool's owner has taken the report of what the attempt
// established, so Holding asked straight after one's own failure includes it. The test stands in
// for the owner and takes the report late.
func TestACallerIsAnsweredAfterTheOwnerHasTheReport(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACallerIsAnsweredAfterTheOwnerHasTheReport")()
	p := &pool{ready: make(chan *job), served: make(chan report), done: make(chan struct{})}
	delivered := make(chan struct{})
	go p.work()
	p.ready <- &job{exec: func() (report, func()) {
		return report{measured: true}, func() { close(delivered) }
	}}
	select {
	case <-delivered:
		t.Fatal("the caller was answered while the owner had not been told")
	// CONFIGURED: the time a delivery that does not wait for the owner is given to happen.
	case <-time.After(100 * time.Millisecond):
	}
	<-p.served
	<-delivered
	p.ready <- nil
}
