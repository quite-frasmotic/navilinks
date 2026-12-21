// Package tests is the HTTP test suite: it builds the navilinks binary, starts it with one
// module against the fakes in package mocks, and checks its behaviour over HTTP.
//
//	go test ./tests/          (NAVILINKS_BIN=<path> tests another binary)
package tests

import (
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	// Not used directly: importing it makes `go test` rerun this package when the service
	// code changes, since the binary built in TestMain is made from it.
	_ "github.com/quite-frasmotic/navilinks/internal/app"
)

const (
	botUA   = "Mozilla/5.0 (compatible; Discordbot/2.0; +https://discordapp.com)"
	humanUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/605.1.15 Safari/605.1.15"
)

var (
	binary     string
	hasFFmpeg  = lookPath("ffmpeg")
	hasFFprobe = lookPath("ffprobe")
)

func lookPath(name string) bool { _, err := exec.LookPath(name); return err == nil }

func TestMain(m *testing.M) {
	binary = os.Getenv("NAVILINKS_BIN")
	if binary == "" {
		dir, err := os.MkdirTemp("", "navilinks-test")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		binary = filepath.Join(dir, "navilinks")
		args := []string{"build", "-o", binary}
		if raceEnabled {
			args = append(args, "-race")
		}
		build := exec.Command("go", append(args, "../cmd/navilinks")...)
		build.Stdout, build.Stderr = os.Stdout, os.Stderr
		if err := build.Run(); err != nil {
			fmt.Fprintln(os.Stderr, "building navilinks:", err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// ------------------------------------------------------------- the service

// service is a running navilinks process.
type service struct {
	URL    string
	cmd    *exec.Cmd
	done   chan struct{}
	mu     sync.Mutex
	output strings.Builder
}

// Logs returns everything the process printed so far.
func (s *service) Logs() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.output.String()
}

func (s *service) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.output.Write(p)
}

// WaitLog waits until the logs match pattern (output reaches us shortly after it is written).
func (s *service) WaitLog(t *testing.T, pattern string) {
	t.Helper()
	re := regexp.MustCompile(pattern)
	until(t, "log "+pattern, func() bool { return re.MatchString(s.Logs()) })
}

// Stop sends SIGTERM and waits for the process to exit.
func (s *service) Stop() {
	s.cmd.Process.Signal(syscall.SIGTERM) // fails harmlessly when it already exited
	<-s.done
}

// ExitCode waits for the process to exit by itself and returns its exit code.
func (s *service) ExitCode(t *testing.T) int {
	select {
	case <-s.done:
		return s.cmd.ProcessState.ExitCode()
	case <-time.After(10 * time.Second):
		t.Fatal("process did not exit")
		return -1
	}
}

// run starts the binary with only env (plus PATH) and args, without waiting for it.
func run(t *testing.T, env map[string]string, args ...string) *service {
	t.Helper()
	s := &service{done: make(chan struct{})}
	s.cmd = exec.Command(binary, args...)
	s.cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	for k, v := range env {
		s.cmd.Env = append(s.cmd.Env, k+"="+v)
	}
	s.cmd.Stdout, s.cmd.Stderr = s, s
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { s.cmd.Wait(); close(s.done) }()
	t.Cleanup(s.Stop)
	return s
}

// start runs one module on a free port and waits until it answers /healthz. Another process can
// take the port first; then it tries again.
func start(t *testing.T, module string, env map[string]string) *service {
	t.Helper()
	for range 5 {
		s := startOnce(t, module, env)
		if s.healthy(t) {
			return s
		}
		if !strings.Contains(s.Logs(), "address already in use") {
			t.Fatalf("%s exited early:\n%s", module, s.Logs())
		}
	}
	t.Fatalf("found no free port for %s", module)
	return nil
}

func startOnce(t *testing.T, module string, env map[string]string) *service {
	t.Helper()
	port := freePort(t)
	full := map[string]string{"MODULES": module, strings.ToUpper(module) + "_PORT": fmt.Sprint(port)}
	for k, v := range env {
		full[k] = v
	}
	s := run(t, full)
	s.URL = fmt.Sprintf("http://127.0.0.1:%d", port)
	return s
}

// healthy waits until the service answers /healthz, or returns false when it exits.
func (s *service) healthy(t *testing.T) (ok bool) {
	t.Helper()
	until(t, "healthy", func() bool {
		select {
		case <-s.done:
			return true
		default:
		}
		res, err := http.Get(s.URL + "/healthz")
		if err != nil {
			return false
		}
		res.Body.Close()
		ok = res.StatusCode == 200
		return ok
	})
	return ok
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// until polls cond every 25 ms for up to 8 s.
func until(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// serve runs handler on a local port for the length of the test.
func serve(t *testing.T, handler http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: handler}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}

// ------------------------------------------------------------- requests

// response is a fully read HTTP response.
type response struct {
	Status int
	Header http.Header
	Body   string
}

var client = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// request sends a request without following redirects. ua defaults to a browser.
func request(t *testing.T, method, url, ua string, headers map[string]string, body string) response {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if ua == "" {
		ua = humanUA
	}
	req.Header.Set("User-Agent", ua)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return response{res.StatusCode, res.Header, string(b)}
}

func get(t *testing.T, url string) response    { return request(t, "GET", url, "", nil, "") }
func botGet(t *testing.T, url string) response { return request(t, "GET", url, botUA, nil, "") }

var metaTag = regexp.MustCompile(`<meta (?:property|name)="([^"]+)" content="([^"]*)">`)

// metaTags maps each OpenGraph/Twitter tag to its (unescaped) values.
func metaTags(page string) map[string][]string {
	tags := map[string][]string{}
	for _, m := range metaTag.FindAllStringSubmatch(page, -1) {
		tags[m[1]] = append(tags[m[1]], html.UnescapeString(m[2]))
	}
	return tags
}

// tag returns the single value of a meta tag, or "" when absent.
func tag(tags map[string][]string, name string) string {
	if len(tags[name]) == 0 {
		return ""
	}
	return tags[name][0]
}

// ------------------------------------------------------------- assertions

func equal[T comparable](t *testing.T, got, want T, what ...any) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", fmt.Sprint(what...), got, want)
	}
}

func contains(t *testing.T, s, sub string, what ...any) {
	t.Helper()
	if !strings.Contains(s, sub) {
		t.Errorf("%s: %q does not contain %q", fmt.Sprint(what...), s, sub)
	}
}

func notContains(t *testing.T, s, sub string, what ...any) {
	t.Helper()
	if strings.Contains(s, sub) {
		t.Errorf("%s: %q contains %q", fmt.Sprint(what...), s, sub)
	}
}

func matches(t *testing.T, s, pattern string, what ...any) {
	t.Helper()
	if !regexp.MustCompile(pattern).MatchString(s) {
		t.Errorf("%s: %q does not match %s", fmt.Sprint(what...), s, pattern)
	}
}
