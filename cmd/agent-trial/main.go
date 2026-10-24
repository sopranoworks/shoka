// Command agent-trial measures whether ask_the_librarian, as semantic search, returns what a client
// agent needs (directive 2026-10-23-what-the-agent-wants).
//
// A real agent loop (a commercial chat model, credentials in the environment) is given tasks over real
// corpora and the product's MCP tools from a REAL shoka server this command starts over a throwaway data
// directory. Every task runs in three arms, the same model and prompt: the full toolset without
// ask_the_librarian; the full toolset; and the full toolset with ask_the_librarian returning what the search
// returns for the question instead of an answer (librarian.return_passages, a second server over the same
// data). The trace is recorded; the composed answer is not graded.
//
// It calls the client model's API and the local backend the configuration names, for as long as the tasks
// take, so it refuses to start without its acknowledgement. Run it through cmd/shoka-test -scope agent.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/agenttrial"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
)

const ack = "i-understand-this-runs-the-agent-trial"

// confirmWindowAsks bounds how many of the tasks' questions are put to the composing server, before any
// trial, to let it learn its window; the first that outgrows the backend's window ends it.
const confirmWindowAsks = 8

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "agent-trial:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		acked      = flag.Bool(ack, false, "required: this calls the client model's API and the local backend for as long as the tasks take")
		configs    = flag.String("configs", "", "the libbench configs file naming Shoka's side (chat backend, embedder, ranking judge)")
		configName = flag.String("config-name", "", "the arm of -configs to use (default: the only one)")
		clientEnv  = flag.String("client-model", "", "the client agent's model id")
		bin        = flag.String("shoka-bin", "", "the shoka server binary to start")
		testData   = flag.String("test-data", "test_data/data", "the data directory holding the operator's corpora (copied, never opened in place)")
		work       = flag.String("work", "", "a directory that does not exist yet: the throwaway data directory, config and server log")
		reuse      = flag.Bool("reuse-work", false, "use an existing -work that a previous run of this command prepared")
		out        = flag.String("out", "", "where the traces and tables are written")
		sets       = flag.String("sets", "operator", "comma separated: operator, where-retrieval-fails, dataset-questions")
		only       = flag.String("tasks", "", "comma separated task ids to run (default: every task of the sets)")
		trials     = flag.Int("trials", 1, "trials per task per arm")
		maxTurns   = flag.Int("max-turns", 20, "model requests one run may take")
		httpPort   = flag.Int("http-port", 19311, "the server's loopback web port")
		mcpPort    = flag.Int("mcp-port", 19312, "the server's loopback MCP port")
	)
	flag.Parse()
	if !*acked {
		return fmt.Errorf("-%s is required: this runs a real agent against a commercial API and the local backend", ack)
	}
	for name, v := range map[string]string{"-configs": *configs, "-client-model": *clientEnv, "-shoka-bin": *bin, "-work": *work, "-out": *out} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	if _, ok := os.LookupEnv("ANTHROPIC_API_KEY"); !ok {
		return fmt.Errorf("ANTHROPIC_API_KEY is not set in the environment")
	}
	if *trials < 1 {
		return fmt.Errorf("-trials must be at least 1")
	}
	cfgs, err := libbench.LoadConfigs(*configs)
	if err != nil {
		return err
	}
	arm, err := pickConfig(cfgs, *configName)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logf := func(f string, a ...any) { fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05 ")+f+"\n", a...) }
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))

	// ---- the tasks, said before anything is sent -----------------------------------------------------
	tasks, projects, err := buildTasks(*sets, *only)
	if err != nil {
		return err
	}
	logf("SIZE: %d tasks x 3 arms x %d trial(s) = %d agent runs; at most %d model requests each (%d requests at most); client model %q",
		len(tasks), *trials, len(tasks)*3**trials, *maxTurns, len(tasks)*3**trials**maxTurns, *clientEnv)
	for _, s := range strings.Split(*sets, ",") {
		n := 0
		for _, t := range tasks {
			if t.Set == strings.TrimSpace(s) {
				n++
			}
		}
		logf("  set %-22s %d tasks", s, n)
	}

	// ---- the data directory --------------------------------------------------------------------------
	base := filepath.Join(*work, "data")
	cfgPath := filepath.Join(*work, "shoka.yaml")
	cfgPassagesPath := filepath.Join(*work, "shoka-passages.yaml")
	if *reuse {
		if _, err := os.Stat(filepath.Join(*work, ".prepared")); err != nil {
			return fmt.Errorf("-reuse-work: %s was not prepared by this command", *work)
		}
	} else {
		if _, err := os.Stat(*work); err == nil {
			return fmt.Errorf("-work %s exists; give a new directory, or -reuse-work", *work)
		}
		if err := prepare(ctx, *testData, base, cfgPath, cfgPassagesPath, arm, *httpPort, *mcpPort, *sets, tasks, projects, logf, log); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*work, ".prepared"), []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}

	// ---- the two servers and the agent ----------------------------------------------------------------
	if _, err := os.Stat(cfgPassagesPath); err != nil {
		return fmt.Errorf("%s is missing: -reuse-work needs a work directory prepared by this version", cfgPassagesPath)
	}
	rowsf, err := os.Create(filepath.Join(*out, "runs.jsonl"))
	if err != nil {
		return err
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)
	var runs []agenttrial.Run

	// phase starts a server from a configuration, runs the given arms of every task against it, and stops it.
	phase := func(name, cfg, logPath string, confirm bool, armsFor func(i int) []agenttrial.Arm) error {
		// DERIVED: the server probes its declared backends at startup and retries an unreachable one for the
		// configured probe budget (90s by default); this waits that, plus the time to bind.
		srv, err := agenttrial.StartServer(ctx, *bin, cfg, logPath, *mcpPort, 3*time.Minute)
		if err != nil {
			return err
		}
		defer srv.Stop()
		logf("%s: server up at %s (log %s)", name, srv.MCPURL, logPath)
		sess, err := mcp.NewClient(&mcp.Implementation{Name: "agent-trial", Version: "0"}, nil).
			Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.MCPURL}, nil)
		if err != nil {
			return err
		}
		defer sess.Close()
		if confirm {
			// The window as the product learns it, before any trial (directive 2026-10-24 section 2). When no
			// step of the ladder states a window the budget starts from the widest documented one and comes
			// down only when a request is refused or answered empty, i.e. when a conversation outgrows the
			// backend's window. So the tasks' own questions are put to ask_the_librarian through the MCP
			// surface, one after another, until the server's log records a correction (or confirmWindowAsks
			// are spent). These asks are not trials and are not counted; the learned window is what the
			// composing arm's trials then run at. If no question outgrew the window, nothing was learned and
			// the report says so.
			for i := 0; i < len(tasks) && i < confirmWindowAsks; i++ {
				t0 := tasks[i]
				logf("%s: confirming the window with one ask_the_librarian (%s), not a trial", name, t0.ID)
				start := time.Now()
				res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: agenttrial.ToolAsk,
					Arguments: map[string]any{"namespace": t0.Namespace, "project_name": t0.Project, "question": t0.Prompt}})
				if err != nil {
					return fmt.Errorf("the confirming ask: %w", err)
				}
				w, _ := agenttrial.ReadWindow(logPath)
				logf("%s: the confirming ask returned after %.0fs, is_error=%v; window in force %d tokens (%s), %d correction step(s)",
					name, time.Since(start).Seconds(), res.IsError, w.Learned, w.LearnedSource, len(w.Steps))
				if len(w.Steps) > 0 {
					break
				}
			}
		}
		ag, err := agenttrial.NewAgent(ctx, agenttrial.Config{
			Model: *clientEnv, MaxTurns: *maxTurns, MaxTokens: 4096,
			// DERIVED: ask_the_librarian answers within the server's own librarian.request_timeout per model
			// round trip and its step budget; this is a hang bound well above both, never a budget.
			CallTimeout: 15 * time.Minute,
		}, sess)
		if err != nil {
			return err
		}
		for i, t := range tasks {
			for trial := 1; trial <= *trials; trial++ {
				for _, a := range armsFor(i) {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					r := ag.RunTask(ctx, t, a, trial)
					runs = append(runs, r)
					_ = enc.Encode(r)
					logf("%-34s %-13s trial %d: reached=%v calls=%d turns=%d tokens=%d wall=%.0fs stop=%s %s",
						t.ID, a, trial, r.Derived.Reached, len(r.Calls), r.Turns, r.Usage.Total(), float64(r.WallMS)/1000, r.Stop, r.Err)
				}
			}
		}
		return nil
	}
	logPath := filepath.Join(*out, "server.log")
	logPassagesPath := filepath.Join(*out, "server-passages.log")
	// Phase 1, the shipped tool: the order of its two arms alternates by task so that neither always runs second.
	if err := phase("composing", cfgPath, logPath, true, func(i int) []agenttrial.Arm {
		if i%2 == 1 {
			return []agenttrial.Arm{agenttrial.ArmWithout, agenttrial.ArmWith}
		}
		return []agenttrial.Arm{agenttrial.ArmWith, agenttrial.ArmWithout}
	}); err != nil {
		return err
	}
	// Phase 2, the switch on.
	if err := phase("passages", cfgPassagesPath, logPassagesPath, false, func(int) []agenttrial.Arm {
		return []agenttrial.Arm{agenttrial.ArmPassages}
	}); err != nil {
		return err
	}

	// ---- the replay and the tables -------------------------------------------------------------------
	tmap := map[string]agenttrial.Task{}
	for _, t := range tasks {
		tmap[t.ID] = t
	}
	searches, err := agenttrial.ReadLibrarianSearches(logPath)
	if err != nil {
		return err
	}
	searchesP, err := agenttrial.ReadLibrarianSearches(logPassagesPath)
	if err != nil {
		return err
	}
	agenttrial.AttachSearches(runs, append(searches, searchesP...))
	windows := map[string]agenttrial.Window{}
	for name, lp := range map[string]string{"composing": logPath, "passages": logPassagesPath} {
		w, err := agenttrial.ReadWindow(lp)
		if err != nil {
			return err
		}
		windows[name] = w
	}
	standings, err := agenttrial.Replay(ctx,
		func() (*storage.FSGitStorage, error) { return agenttrial.Configured(ctx, cfgPath, base, log) },
		func() (*storage.FSGitStorage, error) { return agenttrial.ConfiguredFused(ctx, cfgPath, base, log) },
		runs, tmap)
	if err != nil {
		return err
	}

	if err := writeJSON(filepath.Join(*out, "runs-final.json"), runs); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(*out, "standings.json"), standings); err != nil {
		return err
	}
	return writeTables(filepath.Join(*out, "tables.md"), tasks, runs, standings, windows)
}

func pickConfig(cfgs []libbench.Config, name string) (libbench.Config, error) {
	if name == "" && len(cfgs) == 1 {
		return cfgs[0], nil
	}
	for _, c := range cfgs {
		if c.Name == name {
			return c, nil
		}
	}
	return libbench.Config{}, fmt.Errorf("-config-name %q: the file has %d arms and none is named so", name, len(cfgs))
}

// projectsOf lists the (namespace, project) pairs a set of tasks reads.
func projectsOf(tasks []agenttrial.Task) [][2]string {
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, t := range tasks {
		k := [2]string{t.Namespace, t.Project}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0]+"/"+out[i][1] < out[j][0]+"/"+out[j][1] })
	return out
}

// The projects the two saved sets are built into. The namespace is the harness's own.
const (
	setNS            = "agentbench"
	failuresProject  = "where-fails"
	datasetsProject  = "dataset"
	failuresPerKind  = 1
	datasetPerSource = 2
)

func buildTasks(sets, only string) ([]agenttrial.Task, [][2]string, error) {
	var tasks []agenttrial.Task
	for _, s := range strings.Split(sets, ",") {
		switch strings.TrimSpace(s) {
		case agenttrial.OperatorSet:
			ts, err := agenttrial.OperatorTasks()
			if err != nil {
				return nil, nil, err
			}
			tasks = append(tasks, ts...)
		case "where-retrieval-fails":
			qs, err := libbench.SetCases()["where-retrieval-fails"].Questions()
			if err != nil {
				return nil, nil, err
			}
			tasks = append(tasks, agenttrial.SelectSet("where-retrieval-fails", qs, failuresPerKind, setNS, failuresProject)...)
		case "dataset-questions":
			qs, err := libbench.SetCases()["dataset-questions"].Questions()
			if err != nil {
				return nil, nil, err
			}
			tasks = append(tasks, agenttrial.SelectSet("dataset-questions", qs, datasetPerSource, setNS, datasetsProject)...)
		default:
			return nil, nil, fmt.Errorf("unknown set %q", s)
		}
	}
	if only != "" {
		want := map[string]bool{}
		for _, id := range strings.Split(only, ",") {
			want[strings.TrimSpace(id)] = true
		}
		var keep []agenttrial.Task
		for _, t := range tasks {
			if want[t.ID] {
				keep = append(keep, t)
			}
		}
		tasks = keep
	}
	if len(tasks) == 0 {
		return nil, nil, fmt.Errorf("no task selected")
	}
	return tasks, projectsOf(tasks), nil
}

func prepare(ctx context.Context, testData, base, cfgPath, cfgPassagesPath string, arm libbench.Config, httpPort, mcpPort int, sets string, tasks []agenttrial.Task, projects [][2]string, logf func(string, ...any), log *slog.Logger) error {
	if err := os.MkdirAll(base, 0o755); err != nil {
		return err
	}
	// The operator's projects are copied from the data directory the repository keeps; the sets are built
	// into projects of the harness's own namespace by the sets' own writers.
	for _, p := range projects {
		if p[0] == setNS {
			continue
		}
		if err := agenttrial.CopyProject(testData, base, p[0], p[1]); err != nil {
			return fmt.Errorf("copy %s/%s: %w", p[0], p[1], err)
		}
		logf("copied %s/%s", p[0], p[1])
	}
	if err := agenttrial.CheckNeeded(base, tasks); err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, []byte(agenttrial.ServerConfigYAML(arm, base, httpPort, mcpPort, false)), 0o600); err != nil {
		return err
	}
	// The same server with the one switch on: the tool is registered at startup, so the third arm is a
	// second server over the same data, run after the first has stopped.
	if err := os.WriteFile(cfgPassagesPath, []byte(agenttrial.ServerConfigYAML(arm, base, httpPort, mcpPort, true)), 0o600); err != nil {
		return err
	}
	needSet := map[string]string{"where-retrieval-fails": failuresProject, "dataset-questions": datasetsProject}
	hasSet := false
	for _, p := range projects {
		if p[0] == setNS {
			hasSet = true
		}
	}
	if hasSet {
		plain, err := openPlain(base, log)
		if err != nil {
			return err
		}
		for _, name := range strings.Split(sets, ",") {
			name = strings.TrimSpace(name)
			proj, ok := needSet[name]
			if !ok {
				continue
			}
			n, err := agenttrial.WriteSet(ctx, plain, setNS, proj, libbench.SetCases()[name])
			logf("built %s into %s/%s: %d documents, err=%v", name, setNS, proj, n, err)
			if err != nil {
				_ = plain.Close()
				return err
			}
		}
		if err := plain.Close(); err != nil {
			return err
		}
	}
	// The index, by the product's owner applying the server's own configuration file.
	s, err := agenttrial.Configured(ctx, cfgPath, base, log)
	if err != nil {
		return err
	}
	defer s.Close()
	return agenttrial.BuildIndex(ctx, s, projects, logf)
}
