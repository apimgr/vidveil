//go:build e2e

// Package e2e holds the on-demand browser end-to-end suite (AI.md PART 28).
// It is guarded by the "e2e" build tag so `make test` never runs it.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	browserlog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/security"
	"github.com/chromedp/chromedp"
)

// suite holds every resource shared by the three tiers.
type suite struct {
	projectRoot string
	workDir     string
	artifactDir string
	binary      string
	port        int
	// localBase is the URL the Go test process uses (Tier 1)
	localBase string
	// browserBase is the URL the headless browser uses (Tiers 2 and 3)
	browserBase  string
	server       *exec.Cmd
	serverLog    *os.File
	browserProxy *httptest.Server
	allocCtx     context.Context
	allocCancel  context.CancelFunc
}

var s *suite

// TestMain builds the server, seeds a fresh isolated data directory, starts the
// server on a port in the PART 5 range, connects to headless Chromium, and
// tears everything down afterwards.
func TestMain(m *testing.M) {
	code := 1
	func() {
		var err error
		s, err = newSuite()
		if err != nil {
			fmt.Fprintf(os.Stderr, "e2e setup failed: %v\n", err)
			return
		}
		defer s.teardown()
		code = m.Run()
	}()
	os.Exit(code)
}

func newSuite() (*suite, error) {
	root, err := findProjectRoot()
	if err != nil {
		return nil, err
	}

	st := &suite{projectRoot: root}

	st.workDir = os.Getenv("E2E_WORK_DIR")
	if st.workDir == "" {
		org := ideaValue(root, "project_org")
		internalName := ideaValue(root, "internal_name")
		if org == "" || internalName == "" {
			return nil, fmt.Errorf("IDEA.md must define project_org and internal_name for E2E temp paths")
		}
		projectTempDir := os.Getenv("PROJECT_TMP_DIR")
		if projectTempDir == "" {
			tempRoot := os.Getenv("TMPDIR")
			if tempRoot == "" {
				home, homeErr := os.UserHomeDir()
				if homeErr != nil {
					return nil, fmt.Errorf("resolve home directory for E2E temp paths: %w", homeErr)
				}
				tempRoot = filepath.Join(home, ".local", "tmp")
			}
			projectTempDir = filepath.Join(tempRoot, org, internalName)
		}
		runRoot := filepath.Join(projectTempDir, "runs")
		if err = os.MkdirAll(runRoot, 0o700); err != nil {
			return nil, err
		}
		st.workDir, err = os.MkdirTemp(runRoot, internalName+"-")
		if err != nil {
			return nil, err
		}
	}

	st.artifactDir = os.Getenv("E2E_ARTIFACT_DIR")
	if st.artifactDir == "" {
		st.artifactDir = filepath.Join(st.workDir, "artifacts")
	}
	if err := os.MkdirAll(st.artifactDir, 0o750); err != nil {
		return nil, err
	}

	if err := st.build(); err != nil {
		return nil, err
	}
	if err := st.start(); err != nil {
		st.stopServer()
		if st.serverLog != nil {
			_ = st.serverLog.Close()
		}
		return nil, err
	}
	if err := st.connectBrowser(); err != nil {
		if st.allocCancel != nil {
			st.allocCancel()
		}
		if st.browserProxy != nil {
			st.browserProxy.Close()
		}
		st.stopServer()
		if st.serverLog != nil {
			_ = st.serverLog.Close()
		}
		return nil, err
	}
	return st, nil
}

// findProjectRoot walks up from the working directory until it finds go.mod.
func findProjectRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

func (st *suite) build() error {
	check := exec.Command("go", "run", "./src/specgen", "--check", "--output-dir", filepath.Join(st.workDir, "generated-api"))
	check.Dir = st.projectRoot
	check.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	if out, err := check.CombinedOutput(); err != nil {
		return fmt.Errorf("generated API specification check failed: %v\n%s", err, out)
	}
	binaryDir := filepath.Join(st.workDir, "bin")
	if err := os.MkdirAll(binaryDir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(binaryDir, 0o711); err != nil {
		return fmt.Errorf("allow service user to traverse executable directory: %w", err)
	}
	st.binary = filepath.Join(binaryDir, "vidveil")
	cmd := exec.Command("go", "build", "-tags", "e2e", "-trimpath", "-o", st.binary, "./src")
	cmd.Dir = st.projectRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=-buildvcs=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build failed: %v\n%s", err, out)
	}
	return nil
}

func ideaValue(root, key string) string {
	contents, err := os.ReadFile(filepath.Join(root, "IDEA.md"))
	if err != nil {
		return ""
	}
	prefix := key + ":"
	for _, line := range strings.Split(string(contents), "\n") {
		name, value, found := strings.Cut(strings.TrimSpace(line), ":")
		if found && name+":" == prefix {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// freePort picks an unused port from the 64000-64999 range (AI.md PART 5).
func freePort() (int, error) {
	rnd := rand.New(rand.NewSource(time.Now().UnixNano()))
	for attempt := 0; attempt < 200; attempt++ {
		port := 64000 + rnd.Intn(1000)
		ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", port))
		if err != nil {
			continue
		}
		if cerr := ln.Close(); cerr != nil {
			continue
		}
		return port, nil
	}
	return 0, fmt.Errorf("no free port in 64000-64999")
}

func (st *suite) start() error {
	port, err := freePort()
	if err != nil {
		return err
	}
	st.port = port

	configDir := filepath.Join(st.workDir, "config")
	dataDir := filepath.Join(st.workDir, "data")
	cacheDir := filepath.Join(st.workDir, "cache")
	logDir := filepath.Join(st.workDir, "log")
	for _, dir := range []string{configDir, dataDir, cacheDir, logDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}

	// Hermetic config disables scheduled downloads and gives the full crawl
	// deterministic request ceilings through the owning YAML areas.
	cfg := fmt.Sprintf(`server:
  port: %d
  address: "0.0.0.0"
  mode: development
  seo:
    canonical: "https://vidveil.e2e.test"
  update:
    auto_install: false
`, port)
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(cfg), 0o600); err != nil {
		return err
	}
	areaDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(areaDir, 0o700); err != nil {
		return err
	}
	areaConfigs := []struct {
		name string
		data string
	}{
		{
			name: "app.yml",
			data: `search:
  default_engines:
    - __offline_e2e__
server:
  scheduler:
    tasks:
      ssl_renewal: {enabled: false}
      geoip_update: {enabled: false}
      blocklist_update: {enabled: false}
      security_cleanup: {enabled: false}
      keyserver_retry: {enabled: false}
      cve_update: {enabled: false}
      update_check: {enabled: false}
      token_cleanup: {enabled: false}
      ip_block_cleanup: {enabled: false}
      log_rotation: {enabled: false}
      backup_daily: {enabled: false}
      backup_hourly: {enabled: false}
      disk_check: {enabled: false}
      database_check: {enabled: false}
      healthcheck_self: {enabled: false}
      tor_health: {enabled: false}
      i2p_health: {enabled: false}
`,
		},
		{
			name: "i2p.yml",
			data: `server:
  i2p:
    enabled: false
`,
		},
		{
			name: "security.yml",
			data: `limit:
  read: {requests: 10000, window: 60}
  write: {requests: 10000, window: 60}
  health: {requests: 10000, window: 60}
  strict: {requests: 10000, window: 900}
  auth_failures: {requests: 10000, window: 900}
  global_burst: 20000
`,
		},
	}
	for _, area := range areaConfigs {
		if err := os.WriteFile(filepath.Join(areaDir, area.name), []byte(area.data), 0o600); err != nil {
			return err
		}
	}

	logPath := filepath.Join(st.artifactDir, "server.log")
	st.serverLog, err = os.Create(logPath)
	if err != nil {
		return err
	}

	st.server = exec.Command(st.binary,
		"--config", configDir,
		"--data", dataDir,
		"--cache", cacheDir,
		"--log", logDir,
		"--address", "0.0.0.0",
		"--port", fmt.Sprintf("%d", port),
		"--mode", "development",
	)
	st.server.Stdout = st.serverLog
	st.server.Stderr = st.serverLog
	st.server.Env = append(os.Environ(), "NO_COLOR=1", "TZ=UTC")
	if err := st.server.Start(); err != nil {
		return err
	}

	host := os.Getenv("E2E_SERVER_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	st.localBase = fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := st.waitReady(); err != nil {
		return err
	}
	proxyListener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return fmt.Errorf("listen for browser TLS proxy: %w", err)
	}
	proxyTarget, err := url.Parse(st.localBase)
	if err != nil {
		_ = proxyListener.Close()
		return err
	}
	st.browserProxy = httptest.NewUnstartedServer(httputil.NewSingleHostReverseProxy(proxyTarget))
	st.browserProxy.Listener = proxyListener
	st.browserProxy.StartTLS()
	proxyPort := proxyListener.Addr().(*net.TCPAddr).Port
	st.browserBase = fmt.Sprintf("https://%s:%d", host, proxyPort)

	return nil
}

func (st *suite) waitReady() error {
	deadline := time.Now().Add(90 * time.Second)
	client := &http.Client{Timeout: 5 * time.Second}
	lastStatus := 0
	lastBody := ""
	lastErr := error(nil)
	for time.Now().Before(deadline) {
		resp, err := client.Get(st.localBase + "/server/healthz")
		if err == nil {
			lastStatus = resp.StatusCode
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			lastBody = strings.TrimSpace(string(body))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		} else {
			lastErr = err
		}
		time.Sleep(500 * time.Millisecond)
	}
	logBytes, _ := os.ReadFile(filepath.Join(st.artifactDir, "server.log"))
	return fmt.Errorf("server never became healthy on %s (last status %d, body %q, error %v)\n%s", st.localBase, lastStatus, lastBody, lastErr, logBytes)
}

// connectBrowser attaches to the Chromium sidecar when E2E_CHROME_URL is set,
// and otherwise launches a local headless Chromium.
func (st *suite) connectBrowser() error {
	if endpoint := os.Getenv("E2E_CHROME_URL"); endpoint != "" {
		ws, err := devtoolsWebSocket(endpoint)
		if err != nil {
			return err
		}
		st.allocCtx, st.allocCancel = chromedp.NewRemoteAllocator(context.Background(), ws)
		return nil
	}

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.NoSandbox,
		chromedp.DisableGPU,
		chromedp.Flag("headless", true),
	)
	st.allocCtx, st.allocCancel = chromedp.NewExecAllocator(context.Background(), opts...)
	return nil
}

// devtoolsWebSocket resolves the browser websocket endpoint, rewriting the host
// reported by Chromium (usually localhost) to the address we can actually reach.
func devtoolsWebSocket(endpoint string) (string, error) {
	base, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}

	client := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(60 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(strings.TrimRight(endpoint, "/") + "/json/version")
		if err != nil {
			lastErr = err
			time.Sleep(time.Second)
			continue
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			lastErr = err
			time.Sleep(time.Second)
			continue
		}
		var payload struct {
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		if err := json.Unmarshal(body, &payload); err != nil || payload.WebSocketDebuggerURL == "" {
			lastErr = fmt.Errorf("unexpected /json/version payload: %s", body)
			time.Sleep(time.Second)
			continue
		}
		ws, err := url.Parse(payload.WebSocketDebuggerURL)
		if err != nil {
			return "", err
		}
		ws.Host = base.Host
		return ws.String(), nil
	}
	return "", fmt.Errorf("chromium devtools endpoint %s never answered: %v", endpoint, lastErr)
}

func (st *suite) stopServer() {
	if st.server == nil || st.server.Process == nil {
		return
	}
	_ = st.server.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() {
		_, _ = st.server.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = st.server.Process.Kill()
	}
	st.server = nil
}

func (st *suite) teardown() {
	if st.allocCancel != nil {
		st.allocCancel()
	}
	if st.browserProxy != nil {
		st.browserProxy.Close()
	}
	st.stopServer()
	if st.serverLog != nil {
		_ = st.serverLog.Close()
	}
}

// httpClient returns a cookie-jar client that never follows redirects, so tests
// can assert on 3xx status codes and Location headers directly.
func httpClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	baseURL, err := url.Parse(s.localBase)
	if err != nil {
		t.Fatalf("parse local server URL: %v", err)
	}
	jar.SetCookies(baseURL, []*http.Cookie{{Name: "age_verified", Value: "1", Path: "/"}})
	return &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// get performs a Tier 1 (SSR) request and returns the response and its body.
func get(t *testing.T, client *http.Client, path string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.localBase+path, nil)
	if err != nil {
		t.Fatalf("new request %s: %v", path, err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) vidveil-e2e")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return resp, string(body)
}

// newTab creates a browser tab and records console errors and failed requests.
type tab struct {
	ctx      context.Context
	cancel   context.CancelFunc
	errorsMu chan struct{}
	errors   *[]string
}

func newTab(t *testing.T) *tab {
	return newTabWithTimeout(t, 90*time.Second)
}

func newTabWithTimeout(t *testing.T, duration time.Duration) *tab {
	t.Helper()
	ctx, cancel := chromedp.NewContext(s.allocCtx)
	timed, timeout := context.WithTimeout(ctx, duration)
	browserURL, err := url.Parse(s.browserBase)
	if err != nil {
		t.Fatalf("parse browser server URL: %v", err)
	}
	if err := chromedp.Run(timed,
		chromedp.ActionFunc(func(ctx context.Context) error {
			return security.SetIgnoreCertificateErrors(true).Do(ctx)
		}),
		browserlog.Enable(),
		network.SetCookie("age_verified", "1").WithDomain(browserURL.Hostname()).WithPath("/"),
	); err != nil {
		t.Fatalf("set E2E age verification cookie: %v", err)
	}

	collected := &[]string{}
	lock := make(chan struct{}, 1)
	lock <- struct{}{}

	chromedp.ListenTarget(timed, func(ev interface{}) {
		var msg string
		switch e := ev.(type) {
		case *runtime.EventExceptionThrown:
			if e.ExceptionDetails != nil {
				msg = "exception: " + e.ExceptionDetails.Error()
			}
		case *runtime.EventConsoleAPICalled:
			if e.Type == runtime.APITypeError {
				parts := make([]string, 0, len(e.Args))
				for _, arg := range e.Args {
					parts = append(parts, string(arg.Value))
				}
				msg = "console.error: " + strings.Join(parts, " ")
			}
		case *browserlog.EventEntryAdded:
			if e.Entry != nil && strings.Contains(e.Entry.Text, "Unrecognized feature") {
				msg = "browser warning: " + e.Entry.Text
			}
		}
		if msg == "" {
			return
		}
		<-lock
		*collected = append(*collected, msg)
		lock <- struct{}{}
	})

	tb := &tab{
		ctx: timed,
		cancel: func() {
			timeout()
			cancel()
		},
		errorsMu: lock,
		errors:   collected,
	}
	t.Cleanup(tb.cancel)
	return tb
}

// consoleErrors returns a copy of the console errors seen so far in this tab.
func (tb *tab) consoleErrors() []string {
	<-tb.errorsMu
	out := append([]string(nil), *tb.errors...)
	tb.errorsMu <- struct{}{}
	return out
}

// saveArtifact writes failure evidence to the tempdir, never the project tree.
func saveArtifact(t *testing.T, name, content string) {
	t.Helper()
	safe := strings.NewReplacer("/", "_", " ", "_").Replace(name)
	path := filepath.Join(s.artifactDir, safe)
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		t.Logf("could not write artifact %s: %v", path, err)
		return
	}
	t.Logf("artifact written: %s", path)
}
