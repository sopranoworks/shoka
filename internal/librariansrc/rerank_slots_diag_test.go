package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Does the shipped cross-encoder client produce the same scores at any slot count, and
// while another client is calling the same server? (2026-08-11 directive "same score at
// any slot count", §1-§3)
//
// `09483dd` sends one (query, passage) pair per request, which removes the WITHIN-request
// position artefact. What it cannot remove is a second caller: llama-server fills one
// batch from every slot that is processing (server-context.cpp:3115), so another client's
// pair shares the decode exactly as a second document of Shoka's own request would. This
// probe measures that through the ranking role's `crossencoder` provider itself (pkg/librarian/llm) — the code that ships.
//
// # It measures an endpoint AS IT IS RUNNING, and never varies it
//
// The earlier form of this probe swept the slot count, which meant starting a server per
// configuration. That is now forbidden outright (2026-08-11 "serialise rerank issuance"
// §0) and the readings it produced are retracted: the servers it started were not observed
// to exit, so the slot count in force — the independent variable — was never established.
//
// What replaces it is the standard the client must actually meet: correct at an UNKNOWN,
// changeable configuration. So this probe reads no `/props`, asks for no `total_slots`,
// and does not infer the configuration from timing or from the scores. It points at an
// endpoint that is ALREADY RUNNING and records what that endpoint does. SHOKA_SLOTS_URL
// stays mandatory so a run can never silently address something the operator did not mean.
//
// SHOKA_SLOTS_COMPETITORS=0 (the default here) leaves the endpoint's traffic alone; a
// positive value adds this process's own competing caller, which is a load the operator
// must have agreed to before it is used.
//
// INERT unless SHOKA_SLOTS is set.
//
//	SHOKA_SLOTS=1 SHOKA_SLOTS_URL=http://localhost:11444/v1/rerank SHOKA_SLOTS_LABEL=live \
//	  go test ./internal/librariansrc/ -run TestRerankSlotCount -v -count=1 -timeout 30m

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// slotsCount reads a NON-NEGATIVE count, so that zero competitors is expressible. It is a
// separate reader rather than a relaxed slotsInt because zero is a legitimate answer only
// for "how much traffic of my own should I add", and never for "how many readings".
func slotsCount(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

// slotsScoreRaw is the PRE-SERIALISATION request: one pair, issued with no gate and no
// coordination with anything else this process is doing. It is spelled out here instead of
// borrowed from the shipped client precisely because the shipped client no longer behaves
// this way — that difference is the control.
func slotsScoreRaw(ctx context.Context, client *http.Client, url, query, passage string) (float64, error) {
	buf, err := json.Marshal(map[string]any{"query": query, "documents": []string{passage}, "top_n": 1})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("status %d: %.120s", resp.StatusCode, raw)
	}
	var reply struct {
		Results []struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, err
	}
	if len(reply.Results) != 1 {
		return 0, fmt.Errorf("scored %d results for 1 passage", len(reply.Results))
	}
	return reply.Results[0].Score, nil
}

func slotsSum(v []int) int {
	total := 0
	for _, n := range v {
		total += n
	}
	return total
}

func TestRerankSlotCount(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankSlotCount")()
	if os.Getenv("SHOKA_SLOTS") == "" {
		t.Skip("SHOKA_SLOTS unset — endpoint measurement, not part of the gate")
	}
	url := os.Getenv("SHOKA_SLOTS_URL")
	require.NotEmpty(t, url, "SHOKA_SLOTS_URL must name an ALREADY-RUNNING endpoint; this probe never starts one")
	label := slotEnv("SHOKA_SLOTS_LABEL", "unlabelled")

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()

	ce := crossEncoderService(t, url, "")
	require.NotNil(t, ce)

	reads := slotsInt("SHOKA_SLOTS_READS", 10)
	// Zero by default: the competitor exists to reproduce a SECOND CALLER, and adding one
	// to an endpoint somebody else is using is a load, not an observation.
	competitors := slotsCount("SHOKA_SLOTS_COMPETITORS", 0)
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
		if errors.Is(err, llm.ErrJudgeNotReproducible) {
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

	// Now with a second caller on the same server — only when one was asked for.
	busy := map[string]int{}
	busyOrder := map[string]int{}
	moved, refused, busyReads := 0, 0, 0
	if competitors == 0 {
		t.Logf("[%s] BUSY   skipped: SHOKA_SLOTS_COMPETITORS=0, no traffic of ours added to a shared endpoint", label)
	} else {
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

		// Each busy reading is followed by a SECOND reading of the first pair alone, so
		// the rate at which contention moves a score can be compared with the rate at
		// which a re-read of one pair would notice it.
		busyReads = 2 * reads
		for i := 0; i < busyReads; i++ {
			scores, err := ce.Rerank(ctx, slotsQuery, passages)
			if errors.Is(err, llm.ErrJudgeNotReproducible) {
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
			label, refused, busyReads, moved)
		ccancel()
		wg.Wait()

		t.Logf("[%s] BUSY   %d readings (competitors sent %d requests): %d distinct score vector(s), %d distinct order(s)",
			label, busyReads, slotsSum(sent), len(busy), len(busyOrder))
		for v, n := range busy {
			mark := ""
			if _, ok := quiet[v]; ok {
				mark = "   == the quiet vector"
			}
			t.Logf("    x%d  %s%s", n, v, mark)
		}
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
			if errors.Is(err, llm.ErrJudgeNotReproducible) {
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

	// THE CONTROL. Everything above can also be produced by an endpoint nobody else is
	// using, gate or no gate — "no refusals" is exactly what a quiet judge gives either
	// way. So the same concurrency is now issued in the PRE-SERIALISATION shape: raw
	// one-pair requests, several rankings genuinely in flight at once, no gate between
	// them. If that arm disagrees with itself while the gated arm does not, the gate is
	// what separated them, and the finding does not rest on any retracted reading.
	ungated := map[string]int{}
	ungatedDisagreed := 0
	var umu sync.Mutex
	var uwg sync.WaitGroup
	raw := &http.Client{Timeout: 5 * time.Minute, Transport: testspan.Transport(t, "raw", nil)}
	for i := 0; i < conc; i++ {
		uwg.Add(1)
		go func() {
			defer uwg.Done()
			scores := make([]float64, len(passages))
			for j, p := range passages {
				s, err := slotsScoreRaw(ctx, raw, url, slotsQuery, p)
				if err != nil {
					return
				}
				scores[j] = s
			}
			again, err := slotsScoreRaw(ctx, raw, url, slotsQuery, passages[0])
			if err != nil {
				return
			}
			umu.Lock()
			defer umu.Unlock()
			if again != scores[0] {
				ungatedDisagreed++
			}
			ungated[slotsVector(scores)]++
		}()
	}
	uwg.Wait()
	t.Logf("[%s] UNGATED CONTROL %d rankings at once, pre-serialisation shape: %d distinct score vector(s), %d re-read(s) disagreed",
		label, conc, len(ungated), ungatedDisagreed)
	for v, n := range ungated {
		mark := "   <- NOT the quiet vector"
		if _, ok := quiet[v]; ok {
			mark = "   == the quiet vector"
		}
		t.Logf("    x%d  %s%s", n, v, mark)
	}

	same := "not run"
	if busyReads > 0 {
		agree := len(busy) == 1 && len(quiet) == 1
		for v := range busy {
			_, ok := quiet[v]
			agree = agree && ok
		}
		same = strconv.FormatBool(agree)
	}
	orderStable := len(quietOrder) == 1 && (busyReads == 0 || len(busyOrder) == 1)
	t.Logf("\nSUMMARY %s: quiet-stable=%v quiet-refusals=%d/%d busy-reads=%d busy-stable=%v busy-refusals=%d quiet==busy=%s order-stable=%v concurrent-refusals=%d/%d concurrent-vectors=%d",
		label, len(quiet) == 1, quietRefused, reads, busyReads, len(busy) == 1, refused, same,
		orderStable, concRefused, conc, len(concVectors))
	fmt.Fprintf(os.Stderr, "SLOTS %s quiet=%d/%d busy=%d/%d same=%s concurrent=%d/%d\n",
		label, len(quiet), reads, len(busy), busyReads, same, len(concVectors), conc)
}
