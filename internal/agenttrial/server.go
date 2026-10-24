package agenttrial

// Shoka's side (directive section 1): the REAL server binary, as an agent's MCP client reaches it, over
// a throwaway data directory seeded with the corpora, configured from a test-configuration arm (the
// repository's own configs file, not the deployment's). The harness starts the process and stops it by
// its own PID; it never touches a process it did not start, and never the live server or its data.

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

// ServerConfigYAML is the server's configuration for one arm: the librarian (chat) backend, the
// embedder, the ranking judge, two loopback ports, no authentication, and the log at debug so that the
// librarian's own searches can be read afterwards. Values come from the arm; nothing is a constant here
// but the shape.
func ServerConfigYAML(c libbench.Config, baseDir string, httpPort, mcpPort int, returnPassages bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "server:\n  http:\n    listen: %q\n  mcp:\n    plain:\n      listen: %q\n  auth:\n    enabled: false\n  log:\n    level: \"debug\"\n    format: \"json\"\n",
		fmt.Sprintf("127.0.0.1:%d", httpPort), fmt.Sprintf("127.0.0.1:%d", mcpPort))
	fmt.Fprintf(&b, "storage:\n  base_dir: %q\n", baseDir)
	fmt.Fprintf(&b, "librarian:\n  enabled: true\n  provider: %q\n  model: %q\n", c.Provider, c.Model)
	if c.BaseURL != "" {
		fmt.Fprintf(&b, "  base_url: %q\n", c.BaseURL)
	}
	if returnPassages {
		b.WriteString("  return_passages: true\n")
	}
	if c.ContextTokens > 0 {
		fmt.Fprintf(&b, "  context_tokens: %d\n", c.ContextTokens)
	}
	if c.RerankURL != "" {
		fmt.Fprintf(&b, "  rerank_provider: %q\n  rerank_url: %q\n  rerank_model: %q\n", c.RerankProvider, c.RerankURL, c.RerankModel)
	}
	if c.EmbedModel != "" {
		fmt.Fprintf(&b, "  embedding:\n    enabled: true\n    embedding_model: %q\n", c.EmbedModel)
		if c.EmbedProvider != "" {
			fmt.Fprintf(&b, "    provider: %q\n", c.EmbedProvider)
		}
		if c.EmbedBaseURL != "" {
			fmt.Fprintf(&b, "    embedding_base_url: %q\n", c.EmbedBaseURL)
		}
	}
	return b.String()
}

// CheckNeeded refuses a task whose needed or bearing document is not in the project it will be asked of,
// so a run never measures a question whose answer was never there.
func CheckNeeded(base string, tasks []Task) error {
	for _, t := range tasks {
		if t.Namespace == "" || t.Set != OperatorSet {
			continue
		}
		for _, p := range append(append([]string{}, t.Needed...), t.Bearing...) {
			if _, err := os.Stat(filepath.Join(base, t.Namespace, t.Project, filepath.FromSlash(NormPath(p)))); err != nil {
				return fmt.Errorf("task %s: %s is not in %s/%s: %w", t.ID, p, t.Namespace, t.Project, err)
			}
		}
	}
	return nil
}

// CopyProject copies a project's directory (its git repository included) from a source data
// directory into the throwaway base_dir, and with it the project's catalogue file. The vector and the
// index databases are left out, so the index is built from nothing by the code the product runs.
func CopyProject(srcBase, dstBase, ns, project string) error {
	src := filepath.Join(srcBase, ns, project)
	dst := filepath.Join(dstBase, ns, project)
	if err := copyTree(src, dst); err != nil {
		return err
	}
	cat := filepath.Join(srcBase, ns, project+".db")
	if _, err := os.Stat(cat); err == nil {
		return copyFile(cat, filepath.Join(dstBase, ns, project+".db"))
	}
	return nil
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(out, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			return nil
		default:
			return copyFile(p, out)
		}
	})
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Server is a started shoka process.
type Server struct {
	cmd     *exec.Cmd
	MCPURL  string
	LogPath string
	logf    *os.File
	done    chan struct{} // closed when the process has exited
}

// StartServer starts the binary over the config and waits until its MCP port accepts a connection.
func StartServer(ctx context.Context, bin, configPath, logPath string, mcpPort int, wait time.Duration) (*Server, error) {
	logf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	// The process is bounded by ctx: when the caller's context ends (an interrupt, the orchestrator's
	// deadline) the process is killed, and Stop ends it by the PID it holds otherwise.
	cmd := exec.CommandContext(ctx, bin, "-config", configPath)
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		logf.Close()
		return nil, err
	}
	s := &Server{cmd: cmd, MCPURL: fmt.Sprintf("http://127.0.0.1:%d/mcp", mcpPort), LogPath: logPath, logf: logf}
	s.done = make(chan struct{})
	exited := make(chan error, 1)
	go func() { err := cmd.Wait(); exited <- err; close(s.done) }()
	deadline := time.Now().Add(wait)
	for {
		select {
		case err := <-exited:
			logf.Close()
			return nil, fmt.Errorf("the server exited before serving: %v (see %s)", err, logPath)
		case <-ctx.Done():
			s.Stop()
			return nil, ctx.Err()
		default:
		}
		// DERIVED: a connect to 127.0.0.1 completes in microseconds or is refused at once, so 200ms is
		// three orders of magnitude over it and only ever says "nothing is listening yet".
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", mcpPort), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return s, nil
		}
		if time.Now().After(deadline) {
			s.Stop()
			return nil, fmt.Errorf("the server did not serve within %s (see %s)", wait, logPath)
		}
		// DERIVED: the port opens a second or more after the launch (the server probes its backends
		// first, measured 2.5s here), and nothing announces it, so a quarter second is a tenth of the
		// shortest startup seen and bounds the delay in noticing to that.
		time.Sleep(250 * time.Millisecond)
	}
}

// Stop asks the process this harness started to exit, and kills it if it has not within the grace.
// It signals the PID it holds and no other.
func (s *Server) Stop() {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	// DERIVED: the server's own graceful-shutdown grace is internal/config defaultShutdownGrace; this
	// waits a multiple of it for the process to finish, then kills the PID it started.
	case <-time.After(30 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
	_ = s.logf.Close()
}
