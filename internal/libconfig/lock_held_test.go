package libconfig

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A reload probes the backends it has installed while it holds the lock every reload takes. A
// reload of a corrected file does not wait for the probe of the configuration it corrects.
func TestAReloadIsAnsweredWhileTheProbeBeforeItIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReloadIsAnsweredWhileTheProbeBeforeItIsHeld")()
	o, _, path := owned(t)
	ctx := context.Background()

	good, _ := liveEndpoint(t)
	writeCfg(t, path, libBlock(true, "gpt-a", good, "", false))
	require.True(t, o.Reload(ctx).Configured)

	blocked, release := blockingEndpoint(t)
	writeCfg(t, path, libBlock(true, "gpt-b", good, blocked+"/v1/rerank", false))
	before := o.Generation()
	first := make(chan struct{})
	go func() { defer close(first); o.Reload(ctx) }()
	// The first reload has installed, and is asking the backend that does not answer.
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	for o.Generation() == before {
		<-look.C
	}

	writeCfg(t, path, libBlock(true, "gpt-c", good, "", false))
	second := make(chan struct{})
	go func() { defer close(second); o.Reload(ctx) }()
	// DERIVED: ends the look for an answer, well inside the request ceiling that would
	// otherwise end the held probe.
	given, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	answered := false
	select {
	case <-second:
		answered = true
	case <-given.Done():
	}
	release()
	<-first
	<-second
	require.True(t, answered, "the reload of the corrected file had no answer while the probe before it was held")
}
