package librariansrc_test

// Does the shipped cross-encoder client produce the same scores at any slot count, and
// while another client is calling the same server? (2026-08-11 directive "same score at
// any slot count", §1-§3)
//
// `54e7906` sends one (query, passage) pair per request, which removes the WITHIN-request
// position artefact. What it cannot remove is a second caller: llama-server fills one
// batch from every slot that is processing (server-context.cpp:3115), so another client's
// pair shares the decode exactly as a second document of Shoka's own request would. This
// probe measures both conditions through `librarian.HTTPCrossEncoder` itself — the code
// that ships — against a server the RUNNER started at a known slot count.
//
// It never talks to the operator's judge: SHOKA_SLOTS_URL must be given explicitly and is
// expected to point at a server started for the measurement.
//
// INERT unless SHOKA_SLOTS is set.
//
//	SHOKA_SLOTS=1 SHOKA_SLOTS_URL=http://127.0.0.1:11555/v1/rerank SHOKA_SLOTS_LABEL=np4 \
//	  go test ./internal/librariansrc/ -run TestRerankSlotCount -v -count=1 -timeout 30m

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

const (
	slotsQuery = "which document records the tidal survey"
	slotsOther = "what does the ferry berth allocation notice say"
)

var (
	slotsWords = "harbour ledger alpine railway timetable glass kiln inventory tidal bore survey " +
		"quay warehouse manifest lighthouse keeper roster ferry berth allocation notice "
	slotsNoise = "cornice bracket schedule lantern glazing report dredger rota winch maintenance " +
		"pontoon inspection cable ferry gearbox slipway drainage survey bollard tender "
)

// slotsDoc builds a passage of roughly n repetitions, so the passages are deterministic
// and reproducible without a corpus.
func slotsDoc(words string, n int) string {
	return strings.Repeat(words, n)
}

// slotsVector renders one score vector so two readings can be compared as strings — the
// comparison is on the exact float bits, printed at full precision.
func slotsVector(scores []float64) string {
	parts := make([]string, len(scores))
	for i, s := range scores {
		parts[i] = strconv.FormatFloat(s, 'g', -1, 64)
	}
	return strings.Join(parts, " ")
}

// slotsOrder is what the caller actually consumes: the candidate order the scores imply.
func slotsOrder(scores []float64) string {
	idx := make([]int, len(scores))
	for i := range idx {
		idx[i] = i
	}
	for i := 1; i < len(idx); i++ { // insertion sort, stable, descending
		for j := i; j > 0 && scores[idx[j]] > scores[idx[j-1]]; j-- {
			idx[j], idx[j-1] = idx[j-1], idx[j]
		}
	}
	parts := make([]string, len(idx))
	for i, v := range idx {
		parts[i] = strconv.Itoa(v)
	}
	return strings.Join(parts, ",")
}

// slotsCompetitor posts its OWN multi-document rerank requests to the same server, which
// is what a second caller of a shared judge does.
func slotsCompetitor(ctx context.Context, url string, docs []string, pause time.Duration) int {
	client := &http.Client{Timeout: 2 * time.Minute}
	sent := 0
	for ctx.Err() == nil {
		if pause > 0 {
			select {
			case <-ctx.Done():
				return sent
			case <-time.After(pause):
			}
		}
		body, _ := json.Marshal(map[string]any{"query": slotsOther, "documents": docs})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return sent
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		resp.Body.Close()
		sent++
	}
	return sent
}

// slotsInt reads a positive integer from the environment with a default.
func slotsInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func slotsSum(v []int) int {
	total := 0
	for _, n := range v {
		total += n
	}
	return total
}

func TestRerankSlotCount(t *testing.T) {
	if os.Getenv("SHOKA_SLOTS") == "" {
		t.Skip("SHOKA_SLOTS unset — endpoint measurement, not part of the gate")
	}
	url := os.Getenv("SHOKA_SLOTS_URL")
	require.NotEmpty(t, url, "SHOKA_SLOTS_URL must name a server started FOR THIS MEASUREMENT")
	label := slotEnv("SHOKA_SLOTS_LABEL", "unlabelled")

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	ce := librarian.NewHTTPCrossEncoder(url, "")
	require.NotNil(t, ce)

	reads := slotsInt("SHOKA_SLOTS_READS", 10)
	competitors := slotsInt("SHOKA_SLOTS_COMPETITORS", 2)
	// A competitor that never pauses can starve this client past its own timeout on a
	// CPU server, which measures queueing rather than packing. The pause keeps both
	// callers in flight without one monopolising the slots.
	pause := time.Duration(slotsInt("SHOKA_SLOTS_COMP_PAUSE_MS", 250)) * time.Millisecond

	// Three passages of different lengths, scored in one Rerank call — the shipped client
	// sends them as three separate one-pair requests.
	// Sizes chosen to sit under a 512-token ubatch (a longer pair is refused outright,
	// which is itself evidence that padding a pair to exclude co-tenants is not available
	// to a client) and around the 700-char passages the shipped reranker builds.
	passages := []string{slotsDoc(slotsWords, 2), slotsDoc(slotsWords, 5), slotsDoc(slotsWords, 8)}
	noise := []string{slotsDoc(slotsNoise, 2), slotsDoc(slotsNoise, 4), slotsDoc(slotsNoise, 7)}

	quiet := map[string]int{}
	quietOrder := map[string]int{}
	quietRefused := 0
	for i := 0; i < reads; i++ {
		scores, err := ce.Rerank(ctx, slotsQuery, passages)
		if errors.Is(err, librarian.ErrJudgeNotReproducible) {
			// The shipped client refusing to hand back a ranking it could not reproduce
			// is a RESULT, not a test failure: it is the behaviour under measurement.
			quietRefused++
			continue
		}
		require.NoError(t, err)
		quiet[slotsVector(scores)]++
		quietOrder[slotsOrder(scores)]++
	}
	t.Logf("[%s] QUIET  refusals: %d of %d", label, quietRefused, reads)
	t.Logf("[%s] QUIET  %d readings: %d distinct score vector(s), %d distinct order(s)", label, reads, len(quiet), len(quietOrder))
	for v, n := range quiet {
		t.Logf("    x%d  %s", n, v)
	}

	// Now with a second caller on the same server.
	cctx, ccancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	sent := make([]int, competitors)
	for i := range sent {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sent[i] = slotsCompetitor(cctx, url, noise, pause)
		}(i)
	}
	time.Sleep(time.Second)

	// Each busy reading is followed by a SECOND reading of the first pair alone, so the
	// rate at which contention moves a score can be compared with the rate at which a
	// re-read of one pair would notice it.
	busy := map[string]int{}
	busyOrder := map[string]int{}
	moved, refused := 0, 0
	for i := 0; i < 2*reads; i++ {
		scores, err := ce.Rerank(ctx, slotsQuery, passages)
		if errors.Is(err, librarian.ErrJudgeNotReproducible) {
			refused++
			continue
		}
		require.NoError(t, err)
		busy[slotsVector(scores)]++
		busyOrder[slotsOrder(scores)]++
		if _, ok := quiet[slotsVector(scores)]; !ok {
			moved++
		}
	}
	t.Logf("[%s] BUSY   refusals: %d of %d; accepted readings whose score vector left the quiet value: %d",
		label, refused, 2*reads, moved)
	ccancel()
	wg.Wait()

	t.Logf("[%s] BUSY   %d readings (competitors sent %d requests): %d distinct score vector(s), %d distinct order(s)",
		label, 2*reads, slotsSum(sent), len(busy), len(busyOrder))
	for v, n := range busy {
		mark := ""
		if _, ok := quiet[v]; ok {
			mark = "   == the quiet vector"
		}
		t.Logf("    x%d  %s%s", n, v, mark)
	}

	// The co-tenancy condition, made deterministic: several rankings IN FLIGHT AT ONCE.
	// A second caller is exactly this, and it is the only way to get two pairs into one
	// decode — the measured signature is that four simultaneous identical one-pair
	// requests return two distinct scores at four or sixteen slots and one at one slot.
	conc := slotsInt("SHOKA_SLOTS_CONCURRENT", 4)
	concVectors := map[string]int{}
	concRefused := 0
	var cmu sync.Mutex
	var cwg sync.WaitGroup
	for i := 0; i < conc; i++ {
		cwg.Add(1)
		go func() {
			defer cwg.Done()
			scores, err := ce.Rerank(ctx, slotsQuery, passages)
			cmu.Lock()
			defer cmu.Unlock()
			if errors.Is(err, librarian.ErrJudgeNotReproducible) {
				concRefused++
				return
			}
			if err != nil {
				return
			}
			concVectors[slotsVector(scores)]++
		}()
	}
	cwg.Wait()
	t.Logf("[%s] CONCURRENT %d rankings at once: %d refused, %d distinct score vector(s) among the rest",
		label, conc, concRefused, len(concVectors))
	for v, n := range concVectors {
		mark := ""
		if _, ok := quiet[v]; ok {
			mark = "   == the quiet vector"
		}
		t.Logf("    x%d  %s%s", n, v, mark)
	}

	same := len(busy) == 1 && len(quiet) == 1
	if same {
		for v := range busy {
			_, ok := quiet[v]
			same = same && ok
		}
	}
	t.Logf("\nSUMMARY %s: quiet-stable=%v quiet-refusals=%d busy-stable=%v busy-refusals=%d quiet==busy=%v order-stable=%v concurrent-refusals=%d concurrent-vectors=%d",
		label, len(quiet) == 1, quietRefused, len(busy) == 1, refused, same,
		len(quietOrder) == 1 && len(busyOrder) == 1, concRefused, len(concVectors))
	fmt.Fprintf(os.Stderr, "SLOTS %s quiet=%d busy=%d same=%v refusals=%d/%d\n",
		label, len(quiet), len(busy), same, refused, 2*reads)
}
