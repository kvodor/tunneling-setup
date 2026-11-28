package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// envWithCreds carries only the credentials: the rest of the parameters fall back
// to the built-in defaults, and the router address comes from MT_HOST in the
// environment (the tests point it at a local fake server or a closed port).
const envWithCreds = "MT_USER=admin\nMT_PASS=admin\n"

// configEnvKeys mirrors config.knownKeys: the bash script (and the Go binary)
// reads these from the environment too, so the tests clear them first.
var configEnvKeys = []string{
	"MT_HOST", "MT_USER", "MT_PASS",
	"LAN_SUBNET", "TUNNEL_GW", "TABLE", "DST_LIST", "STAGE_LIST",
	"SCHED_TIME", "SYNC_INTERVAL",
}

// writeEnvFile puts content into a temporary env file and returns its path.
func writeEnvFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write env file: %v", err)
	}
	return path
}

// routingFile is the repository configuration: the test binary does not sit next
// to routing.yml, so the dispatcher tests point CONFIG_FILE at the real file.
func routingFile(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("..", "..", "routing.yml"))
	if err != nil {
		t.Fatalf("routing.yml path: %v", err)
	}
	return path
}

func TestUnknownOption(t *testing.T) {
	t.Setenv("ENV_FILE", writeEnvFile(t, envWithCreds))

	var out bytes.Buffer
	if code := run([]string{"--bogus"}, &out, io.Discard); code != exitUsage {
		t.Fatalf("unknown option exit code = %d, want %d", code, exitUsage)
	}
	// bash: c_err "unknown option: $1"; usage  (both to stdout)
	want := "\033[31munknown option: --bogus\033[0m\n" + usageText
	if out.String() != want {
		t.Fatalf("unknown option output differs: %s", diffLines(want, out.String()))
	}
}

// --print-config prints routing.yml as YAML and needs neither credentials nor the
// network.
func TestPrintConfig(t *testing.T) {
	for _, key := range configEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv("CONFIG_FILE", "")
	t.Setenv("ENV_FILE", filepath.Join(t.TempDir(), "absent.env"))

	var out, errBuf bytes.Buffer
	code := run([]string{"--print-config", "--config", filepath.Join("..", "..", "routing.yml")}, &out, &errBuf)
	if code != exitOK {
		t.Fatalf("exit code = %d, want %d (stderr %q)", code, exitOK, errBuf.String())
	}
	for _, want := range []string{"# ", "version: 1", "list: vpn-extra", "wildcards:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not contain %q:\n%s", want, out.String())
		}
	}
}

func TestConfigFlagNeedsValue(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"--print-config", "--config"}, &out, io.Discard); code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(out.String(), "--config needs a file path") {
		t.Errorf("usage error missing:\n%s", out.String())
	}
}

func TestPrintConfigInvalid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routing.yml")
	if err := os.WriteFile(path, []byte("version: 2\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	var out, errBuf bytes.Buffer
	if code := run([]string{"--print-config", "--config", path}, &out, &errBuf); code != exitUsage {
		t.Fatalf("exit code = %d, want %d (stdout %q)", code, exitUsage, out.String())
	}
	if !strings.Contains(errBuf.String(), "version:") {
		t.Errorf("validation error missing: %q", errBuf.String())
	}
}

func TestDispatch(t *testing.T) {
	withCreds := writeEnvFile(t, envWithCreds)
	withoutCreds := writeEnvFile(t, "MT_HOST=192.168.88.1\n")
	missing := filepath.Join(t.TempDir(), "absent.env")

	tests := []struct {
		name     string
		args     []string
		envFile  string
		envUser  string
		envPass  string
		wantCode int
		wantOut  []string
		wantErr  []string
	}{
		{"default mode is setup", nil, withCreds, "", "", exitFailed,
			[]string{"== Preflight ==", "cannot talk to the RouterOS REST API"}, nil},
		{"--setup against an unreachable router", []string{"--setup"}, withCreds, "", "", exitFailed,
			[]string{"== Preflight ==", "cannot talk to the RouterOS REST API"}, nil},
		{"--all against an unreachable router", []string{"--all"}, withCreds, "", "", exitFailed,
			[]string{"== Preflight ==", "cannot talk to the RouterOS REST API"}, nil},
		{"--update against an unreachable router", []string{"--update"}, withCreds, "", "", exitFailed,
			nil, []string{"mikrotik-routing: GET /system/script"}},
		{"--update-only against an unreachable router", []string{"--update-only"}, withCreds, "", "", exitFailed,
			nil, []string{"mikrotik-routing: GET /system/script"}},
		{"--verify against an unreachable router", []string{"--verify"}, withCreds, "", "", exitFailed,
			[]string{"== Environment ==", "env file:", "settings:", "table vpn | list vpn-dst"},
			[]string{"mikrotik-routing: GET /routing/table"}},
		{"--test against an unreachable router", []string{"--test"}, withCreds, "", "", exitFailed,
			nil, []string{"mikrotik-routing: GET /ip/firewall/address-list"}},
		{"--cleanup against an unreachable router", []string{"--cleanup"}, withCreds, "", "", exitFailed,
			nil, []string{"mikrotik-routing: GET /system/script"}},
		{"--print-rsc needs no credentials", []string{"--print-rsc"}, withoutCreds, "", "", exitOK,
			[]string{"########## vpn-setup (RouterOS) ##########", "########## vpn-host-sync (RouterOS) ##########"}, nil},
		{"--verify without credentials", []string{"--verify"}, withoutCreds, "", "", exitUsage,
			[]string{"RouterOS credentials are not set", withoutCreds}, nil},
		{"--verify with a missing env file", []string{"--verify"}, missing, "", "", exitUsage,
			[]string{"RouterOS credentials are not set", missing}, nil},
		{"credentials from the environment", []string{"--verify"}, missing, "admin", "admin", exitFailed,
			[]string{"not found - using built-in defaults", "== Environment =="},
			[]string{"mikrotik-routing: GET /routing/table"}},
		{"unknown option", []string{"--foo"}, withCreds, "", "", exitUsage,
			[]string{"unknown option: --foo", "Usage"}, nil},
		{"-h", []string{"-h"}, withCreds, "", "", exitOK, []string{"Usage"}, nil},
		{"--help", []string{"--help"}, withCreds, "", "", exitOK, []string{"Usage"}, nil},
		{"help", []string{"help"}, withCreds, "", "", exitOK, []string{"Usage"}, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// independent of the environment the test run started in
			for _, key := range configEnvKeys {
				t.Setenv(key, "")
			}
			t.Setenv("MT_USER", tt.envUser)
			t.Setenv("MT_PASS", tt.envPass)
			t.Setenv("ENV_FILE", tt.envFile)
			t.Setenv("CONFIG_FILE", routingFile(t))
			// never let a unit test talk to the real router
			t.Setenv("MT_HOST", closedHost(t))

			var out, errBuf bytes.Buffer
			code := run(tt.args, &out, &errBuf)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout %q, stderr %q)", code, tt.wantCode, out.String(), errBuf.String())
			}
			for _, want := range tt.wantOut {
				if !strings.Contains(out.String(), want) {
					t.Errorf("stdout does not contain %q; got %q", want, out.String())
				}
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(errBuf.String(), want) {
					t.Errorf("stderr does not contain %q; got %q", want, errBuf.String())
				}
			}
		})
	}
}

// --print-rsc works from the binary alone: with the router pointed at a live fake
// server, the mode must not send a single request.
func TestPrintRSCDoesNotTouchNetwork(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer srv.Close()

	for _, key := range configEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv("ENV_FILE", writeEnvFile(t, envWithCreds))
	t.Setenv("CONFIG_FILE", routingFile(t))
	t.Setenv("MT_HOST", strings.TrimPrefix(srv.URL, "http://"))

	var out bytes.Buffer
	if code := run([]string{"--print-rsc"}, &out, io.Discard); code != exitOK {
		t.Fatalf("--print-rsc exit code = %d, want %d", code, exitOK)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) > 0 {
		t.Fatalf("--print-rsc queried the router: %v", hits)
	}
}

// closedHost returns a loopback address where nothing listens, so a mode that
// talks to the router fails fast instead of reaching the real one.
func closedHost(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// fakeRouter answers GET requests with minimal RouterOS-shaped JSON and records
// every attempt to change something. It also answers the "?name=" script lookup
// that the push and run helpers need. The second result returns the recorded
// write attempts.
func fakeRouter(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	responses := map[string]string{
		"/routing/table":               `[{".id":"*0","name":"main","fib":""},{".id":"*1","name":"vpn","fib":""}]`,
		"/ip/route?routing-table=vpn":  `[]`,
		"/ip/route?routing-table=main": `[]`,
		"/ip/firewall/mangle":          `[]`,
		"/ip/firewall/raw":             `[]`,
		"/ip/firewall/filter":          `[]`,
		"/system/script":               `[]`,
		"/system/scheduler":            `[]`,
		"/file":                        `[]`,
		"/log":                         `[]`,
	}

	var mu sync.Mutex
	var writes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.RequestURI())
			mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		path := strings.TrimPrefix(r.URL.RequestURI(), "/rest")
		if strings.HasPrefix(path, "/system/script?name=") {
			name := strings.TrimPrefix(path, "/system/script?name=")
			_, _ = io.WriteString(w, `[{".id":"*`+name+`"}]`)
			return
		}
		if body, ok := responses[path]; ok {
			_, _ = io.WriteString(w, body)
			return
		}
		if strings.HasPrefix(path, "/ip/firewall/address-list?list=") {
			_, _ = io.WriteString(w, "[]") // no entries in the fake
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), writes...)
	}
}

// useFakeRouter points the binary at the fake router for the duration of the test.
func useFakeRouter(t *testing.T, srv *httptest.Server) {
	t.Helper()
	for _, key := range configEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv("ENV_FILE", writeEnvFile(t, envWithCreds))
	t.Setenv("CONFIG_FILE", routingFile(t))
	t.Setenv("MT_HOST", strings.TrimPrefix(srv.URL, "http://"))
}

// Without routing.yml no mode can know what to route: fail before touching the
// router, with the hint to copy the example file.
func TestMissingRoutingConfig(t *testing.T) {
	for _, key := range configEnvKeys {
		t.Setenv(key, "")
	}
	t.Setenv("ENV_FILE", writeEnvFile(t, envWithCreds))
	t.Setenv("MT_HOST", closedHost(t))
	t.Setenv("CONFIG_FILE", filepath.Join(t.TempDir(), "absent.yml"))

	var out, errBuf bytes.Buffer
	if code := run([]string{"--verify"}, &out, &errBuf); code != exitFailed {
		t.Fatalf("exit code = %d, want %d (stderr %q)", code, exitFailed, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "routing.example.yml") {
		t.Errorf("error does not hint at routing.example.yml: %q", errBuf.String())
	}
}

// --verify is read-only end to end: GET requests only. A passing run proves it.
func TestVerifyNoWrites(t *testing.T) {
	srv, writes := fakeRouter(t)
	useFakeRouter(t, srv)

	var out bytes.Buffer
	if code := run([]string{"--verify"}, &out, io.Discard); code != exitOK {
		t.Fatalf("--verify exit code = %d, want %d (output %q)", code, exitOK, out.String())
	}
	if w := writes(); len(w) > 0 {
		t.Fatalf("--verify sent write requests: %v", w)
	}
	for _, want := range []string{"== Environment ==", "== Routing ==", "== Address lists ==", "== Router log (vpn-*) =="} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("--verify output does not contain %q", want)
		}
	}
}

// --dry-run prints the requests a mode would send and sends none of them: the
// router keeps its configuration even for --update.
func TestDryRunPlansAndDoesNotWrite(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"--update --dry-run", []string{"--update", "--dry-run"}, 6}, // 3 x (push + run)
		{"--dry-run --update", []string{"--dry-run", "--update"}, 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, writes := fakeRouter(t)
			useFakeRouter(t, srv)

			var out, errBuf bytes.Buffer
			if code := run(tt.args, &out, &errBuf); code != exitOK {
				t.Fatalf("exit code = %d, want %d (stderr %q)", code, exitOK, errBuf.String())
			}
			if w := writes(); len(w) > 0 {
				t.Fatalf("dry run sent write requests: %v", w)
			}

			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if len(lines) != tt.want {
				t.Fatalf("planned %d request(s), want %d:\n%s", len(lines), tt.want, out.String())
			}
			for _, line := range lines {
				if !strings.HasPrefix(line, "PATCH ") && !strings.HasPrefix(line, "POST ") {
					t.Errorf("unexpected plan line %q", line)
				}
				if !strings.Contains(line, " digest=") {
					t.Errorf("plan line without digest: %q", line)
				}
			}
			if !strings.Contains(errBuf.String(), "dry run - 6 request(s) planned, nothing was sent") {
				t.Errorf("summary missing: %q", errBuf.String())
			}
		})
	}
}

// diffLines reports the first line where want and got differ.
func diffLines(want, got string) string {
	w := strings.Split(want, "\n")
	g := strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if wl != gl {
			return fmt.Sprintf("line %d: want %q, got %q", i+1, wl, gl)
		}
	}
	return "no difference"
}
