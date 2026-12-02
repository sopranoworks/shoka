package tests

// THE OPERATOR'S PATH, IN DOCKER (directives/2026-12-01-shoka-cli-global-https.md §4).
//
// The server image is built from the tree; a real TLS-terminating reverse proxy (nginx, a test CA
// that signs a certificate for the external name) stands in front of its OAuth listener; the plain
// listener is up beside it; a token is minted through the form's own action; and the built CLI,
// in a container on the same network, is run against https://<external name>/mcp, the internal
// OAuth address and the plain listener.
//
// ISOLATION. Everything lives on a Docker network made for the run with --internal, no port is
// published to the host, the CLI runs in a container on that network, the data is in a volume made
// for the run, and every object carries the label dockerRunLabel=<run id> and is removed after
// with that label (and its exact name), never by pattern. The run ends by logging the empty
// `docker ps -a`, `network ls` and `volume ls` for its label. The live server is never used.
//
// IMAGES. The binaries are built from the tree on the host (static, linux) and copied into images
// built FROM the images in dockerBaseImages already on the machine, with --pull=false: the run pulls
// nothing. If docker or an image is absent the test is skipped on a developer's machine and says so;
// under CI (CI=true) it FAILS naming what is missing, and ci.yml's go job pulls those images, by the
// digests pinned in dockerBaseImages, before the tests.
//
// WHERE THE WAITS COME FROM.
//
// DERIVED — dockerStartDeadline bounds the wait for the server and the proxy to accept
// connections. The server's start is a git scan of two small projects plus listener binds; the
// slowest start of the built server measured on this machine (the hermetic live tests, which
// start the same binary and wait on the same ports) is under a second, and a container adds the
// namespace set-up of rootless Docker (a second or two), so sixty seconds is a hang bound.
//
// DERIVED — dockerCmdDeadline bounds one docker command. `docker build` of an image that
// copies a file onto a local base is a few seconds; 120 s is a hang bound.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// dockerBaseImages are the images the three Dockerfiles below are built FROM, and the ONLY place their
// names are written: the Dockerfiles are made from this table, the precondition checks it, and CI's go
// job reads it (the line shape `{"name", "sha256:..."},` below is what ci.yml's pull step matches) to
// pull exactly these, by the digest of the index the registry served for the tag when it was pinned
// (read from the registry's API, not from any machine). TestCIPullsTheDockerPathBaseImages holds that.
var dockerBaseImages = []struct{ Name, Digest string }{
	{"alpine:3", "sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf"},
	{"nginx:alpine", "sha256:7fc0fb4af7bf006aeb31aea88069976060f8f0a0a86b667126742cc17f4e31ae"},
}

// dockerBasesOverrideEnv replaces, for the PRECONDITION check only, the names looked for. It exists so
// the failure path of the test can be shown on a machine that has the real images, with a name that does
// not exist; nothing sets it.
const dockerBasesOverrideEnv = "SHOKA_DOCKERPATH_CHECK_BASES"

const (
	dockerLabelKey      = "shoka-test-run"
	dockerStartDeadline = 60 * time.Second
	dockerCmdDeadline   = 120 * time.Second
	externalName        = "shoka.public.test"
	plainToken          = "static-token-for-the-docker-test"
)

type dockerRun struct {
	t     *testing.T
	id    string
	label string // dockerLabelKey=id
}

// docker runs one docker command bounded by dockerCmdDeadline; in is stdin.
func (d *dockerRun) docker(in string, args ...string) (string, error) {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dockerCmdDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	if in != "" {
		cmd.Stdin = strings.NewReader(in)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func (d *dockerRun) must(args ...string) string {
	d.t.Helper()
	out, err := d.docker("", args...)
	if err != nil {
		d.t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func goBuildStatic(t *testing.T, out, pkg string, tags string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), buildDeadline)
	defer cancel()
	args := []string{"build", "-o", out}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, pkg)...)
	cmd.Dir = ".."
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building %s: %v\n%s", pkg, err, b)
	}
}

// testCA makes a CA and a certificate for name signed by it.
func testCA(t *testing.T, name string) (caPEM, certPEM, keyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "shoka docker test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, _ := x509.MarshalECPrivateKey(leafKey)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

const dockerShokaYAML = `server:
  http:
    listen: ":8080"
  mcp:
    plain:
      listen: ":8081"
      bearer_auth: true
    oauth:
      listen: ":8082"
      external_url: "https://` + externalName + `"
      consent_credential: "docker-test-consent-credential-not-a-secret"
  auth:
    enabled: true
    tokens: ["` + plainToken + `"]
    allowed_origins: ["http://shoka:8080"]
  log:
    level: info
    format: text
storage:
  base_dir: /data
  drift_scan:
    on_startup: false
  lost_found:
    enabled: false
  index:
    enabled: false
`

const dockerNginx = `events {}
http {
  server {
    listen 443 ssl;
    server_name ` + externalName + `;
    ssl_certificate /etc/nginx/tls/server.crt;
    ssl_certificate_key /etc/nginx/tls/server.key;
    location / {
      proxy_pass http://shoka:8082;
      proxy_http_version 1.1;
      proxy_set_header Host $host;
      proxy_set_header X-Forwarded-Proto https;
      proxy_set_header X-Forwarded-Host $host;
      proxy_buffering off;
      proxy_read_timeout 60s;
    }
  }
}
`

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// dockerReporter is the part of *testing.T the precondition uses, so the rule can be tested.
type dockerReporter interface {
	Helper()
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// dockerPreconditions reports whether the run can start: docker is present and every base image is on
// the machine. Where one is not, under CI (the CI variable is "true", which GitHub Actions sets) that is
// a FAILURE naming what is missing - a runner that cannot run the operator's path has not checked it,
// and a skip would read as a pass. On a developer's machine it is a skip that says NOT RUN and why, and
// the session pulls nothing.
func dockerPreconditions(t dockerReporter, inCI bool, haveDocker func() error, haveImage func(name string) error, names []string) bool {
	t.Helper()
	missing := func(format string, args ...any) bool {
		if inCI {
			t.Fatalf("CI=true and "+format+": the operator's path in Docker was not checked. ci.yml's go job pulls the base images before the tests; a missing one is a failure here, not a skip", args...)
		} else {
			t.Skipf("NOT RUN: "+format, args...)
		}
		return false
	}
	if err := haveDocker(); err != nil {
		return missing("docker is not available (%v)", err)
	}
	for _, name := range names {
		if err := haveImage(name); err != nil {
			return missing("the base image %s is not on this machine (the run pulls nothing)", name)
		}
	}
	return true
}

func TestTheOperatorsPathInDocker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOperatorsPathInDocker")()
	if testing.Short() {
		t.Skip("NOT RUN: -short")
	}
	idb := make([]byte, 6)
	_, _ = rand.Read(idb)
	d := &dockerRun{t: t, id: hex.EncodeToString(idb)}
	d.label = dockerLabelKey + "=" + d.id
	names := make([]string, 0, len(dockerBaseImages))
	for _, b := range dockerBaseImages {
		names = append(names, b.Name)
	}
	if o := os.Getenv(dockerBasesOverrideEnv); o != "" {
		names = strings.Split(o, ",")
	}
	if !dockerPreconditions(t, os.Getenv("CI") == "true",
		func() error { _, err := exec.LookPath("docker"); return err },
		func(name string) error { _, err := d.docker("", "image", "inspect", name); return err },
		names) {
		return
	}

	name := func(s string) string { return "shoka-dp-" + d.id + "-" + s }
	netName, vol := name("net"), name("data")
	images := []string{name("server"), name("proxy"), name("tools")}
	containers := []string{name("server"), name("proxy"), name("cli")}

	t.Cleanup(func() {
		for _, c := range containers {
			_, _ = d.docker("", "rm", "-f", "-v", c)
		}
		_, _ = d.docker("", "network", "rm", netName)
		_, _ = d.docker("", "volume", "rm", "-f", vol)
		for _, im := range images {
			_, _ = d.docker("", "image", "rm", "-f", im)
		}
		for _, args := range [][]string{
			{"ps", "-a", "--filter", "label=" + d.label},
			{"network", "ls", "--filter", "label=" + d.label},
			{"volume", "ls", "--filter", "label=" + d.label},
			{"image", "ls", "--filter", "label=" + d.label},
		} {
			out, _ := d.docker("", args...)
			t.Logf("after the run, docker %s:\n%s", strings.Join(args, " "), out)
		}
	})

	// --- build context: binaries from the tree, configuration, test CA
	ctxDir := t.TempDir()
	goBuildStatic(t, filepath.Join(ctxDir, "shoka"), "./cmd/shoka", "")
	goBuildStatic(t, filepath.Join(ctxDir, "shoka-cli"), "./cmd/shoka-cli", "")
	goBuildStatic(t, filepath.Join(ctxDir, "driver"), "./tests/dockerpath/driver", "devtool")
	ca, crt, key := testCA(t, externalName)
	writeFiles(t, ctxDir, map[string]string{
		"shoka.yaml": dockerShokaYAML, "nginx.conf": dockerNginx,
		"ca.crt": string(ca), "server.crt": string(crt), "server.key": string(key),
		"Dockerfile.server": "FROM " + dockerBaseImages[0].Name + "\nCOPY shoka /usr/local/bin/shoka\nCOPY shoka.yaml /etc/shoka/shoka.yaml\nENTRYPOINT [\"/usr/local/bin/shoka\", \"--config\", \"/etc/shoka/shoka.yaml\"]\n",
		"Dockerfile.proxy":  "FROM " + dockerBaseImages[1].Name + "\nCOPY nginx.conf /etc/nginx/nginx.conf\nCOPY server.crt server.key /etc/nginx/tls/\n",
		"Dockerfile.tools":  "FROM " + dockerBaseImages[0].Name + "\nCOPY shoka-cli driver /usr/local/bin/\nCOPY ca.crt /etc/test-ca.crt\nENV SSL_CERT_FILE=/etc/test-ca.crt\n",
	})
	for i, df := range []string{"Dockerfile.server", "Dockerfile.proxy", "Dockerfile.tools"} {
		d.must("build", "--pull=false", "--label", d.label, "-t", images[i], "-f", filepath.Join(ctxDir, df), ctxDir)
	}

	// --- the isolated network, the volume, the seed
	d.must("network", "create", "--internal", "--label", d.label, netName)
	d.must("volume", "create", "--label", d.label, vol)
	d.must("run", "--rm", "--label", d.label, "--network", "none", "-v", vol+":/data", "--entrypoint", "driver", images[2], "seed", "/data")

	d.must("run", "-d", "--label", d.label, "--name", containers[0], "--network", netName, "--network-alias", "shoka", "-v", vol+":/data", images[0])
	d.must("run", "-d", "--label", d.label, "--name", containers[1], "--network", netName, "--network-alias", externalName, images[1])
	d.must("run", "-d", "--label", d.label, "--name", containers[2], "--network", netName, "--entrypoint", "sleep", images[2], "3600")

	exec1 := func(in string, args ...string) (string, int) {
		a := []string{"exec"}
		if in != "" {
			a = append(a, "-i")
		}
		out, err := d.docker(in, append(append(a, containers[2]), args...)...)
		if ee, ok := err.(*exec.ExitError); ok {
			return out, ee.ExitCode()
		} else if err != nil {
			t.Fatalf("docker exec %v: %v\n%s", args, err, out)
		}
		return out, 0
	}
	for _, hp := range []string{"shoka:8080", "shoka:8081", "shoka:8082", externalName + ":443"} {
		deadline := time.Now().Add(dockerStartDeadline)
		for {
			if _, code := exec1("", "driver", "wait", hp); code == 0 {
				break
			}
			if time.Now().After(deadline) {
				logs, _ := d.docker("", "logs", containers[0])
				t.Fatalf("%s did not accept connections within %s\nserver log:\n%s", hp, dockerStartDeadline, logs)
			}
			time.Sleep(250 * time.Millisecond)
		}
	}

	mint := func(scope string) (string, string) {
		out, code := exec1("", "env", "SHOKA_WEB_TOKEN="+plainToken, "driver", "mint", "http://shoka:8080", scope)
		if code != 0 {
			return "", strings.TrimSpace(out)
		}
		return strings.TrimSpace(out), ""
	}

	endpoints := []struct {
		name, url string
		oauth     bool
	}{
		{"global-https", "https://" + externalName + "/mcp", true},
		{"internal-oauth", "http://shoka:8082/mcp", true},
		{"plain", "http://shoka:8081/mcp", false},
	}
	for _, e := range endpoints {
		t.Run(e.name, func(t *testing.T) {
			env := "e-" + e.name
			token := plainToken
			if e.oauth {
				var denied string
				if token, denied = mint("*:rw"); token == "" {
					t.Fatalf("the form refused *:rw: %s", denied)
				}
			}
			if out, code := exec1(token+"\n", "shoka-cli", "auth", "--env", env, "--endpoint", e.url); code != 0 {
				t.Fatalf("auth: exit %d\n%s", code, out)
			}
			out, code := exec1("", "shoka-cli", "projects", "--env", env)
			if code != 0 || !strings.Contains(out, "docs/notes\n") || !strings.Contains(out, "other/vault\n") || strings.Contains(out, "{") {
				t.Fatalf("projects with *:rw: exit %d\n%s", code, out)
			}
			if out, code := exec1("", "sh", "-c", "printf '# hello\\n' > /tmp/hello-"+e.name+".md"); code != 0 {
				t.Fatalf("writing the local file: %s", out)
			}
			for _, dest := range []string{"/docs/notes/inbox/" + e.name + ".md", "/other/vault/" + e.name + ".md"} {
				out, code = exec1("", "shoka-cli", "file", "add", "--env", env, "/tmp/hello-"+e.name+".md", dest)
				if code != 0 || !strings.HasPrefix(out, "added "+strings.TrimPrefix(dest, "/")) {
					t.Fatalf("file add %s with *:rw: exit %d\n%s", dest, code, out)
				}
			}
			if !e.oauth {
				return
			}
			// *:r, as the operator's own scope family: lists, and a write is refused naming the scope.
			ro, denied := mint("*:r")
			if ro == "" {
				t.Fatalf("the form refused *:r: %s", denied)
			}
			if out, code := exec1(ro+"\n", "shoka-cli", "auth", "--env", env+"-r", "--endpoint", e.url); code != 0 {
				t.Fatalf("auth *:r: exit %d\n%s", code, out)
			}
			if out, code := exec1("", "shoka-cli", "projects", "--env", env+"-r"); code != 0 || !strings.Contains(out, "docs/notes") {
				t.Fatalf("projects with *:r: exit %d\n%s", code, out)
			}
			out, code = exec1("", "shoka-cli", "file", "add", "--env", env+"-r", "/tmp/hello-"+e.name+".md", "/docs/notes/ro-"+e.name+".md")
			if code == 0 || !strings.Contains(out, `"*:r"`) || !strings.Contains(out, "write") {
				t.Fatalf("file add with *:r: exit %d; it must be refused naming \"*:r\" and write:\n%s", code, out)
			}
		})
	}
}
