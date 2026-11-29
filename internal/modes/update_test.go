package modes

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"miktunnel/internal/config"
	"miktunnel/internal/routing"
)

// call is one request the fake router received.
type call struct {
	method, uri, body string
}

// routerFake answers the endpoints --update touches and records every request, so
// the order of the operations can be asserted.
type routerFake struct {
	mu           sync.Mutex
	calls        []call
	failRun      map[string]string // script name -> body returned for its run
	missing      map[string]bool   // scripts that do not exist on the fake
	failResource bool              // answer 500 on /system/resource (preflight test)
}

func (f *routerFake) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls = append(f.calls, call{method: r.Method, uri: r.URL.RequestURI(), body: string(raw)})
		f.mu.Unlock()

		uri := r.URL.RequestURI()
		switch {
		case strings.HasPrefix(uri, "/rest/system/script?name="):
			name := strings.TrimPrefix(uri, "/rest/system/script?name=")
			if f.missing[name] {
				io.WriteString(w, `[]`)
				return
			}
			io.WriteString(w, `[{".id":"*`+name+`"}]`)
		case r.Method == http.MethodPatch || r.Method == http.MethodPut:
			io.WriteString(w, `[]`)
		case r.Method == http.MethodDelete:
			io.WriteString(w, `[]`)
		case uri == "/rest/system/script/run":
			var p struct {
				Number string `json:"number"`
			}
			_ = json.Unmarshal(raw, &p)
			if body, ok := f.failRun[strings.TrimPrefix(p.Number, "*")]; ok {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, body)
				return
			}
			io.WriteString(w, `[]`)
		case strings.HasPrefix(uri, "/rest/ip/firewall/address-list?list="), uri == "/rest/log":
			io.WriteString(w, `[]`)
		case uri == "/rest/system/script", uri == "/rest/system/scheduler", uri == "/rest/file",
			strings.HasPrefix(uri, "/rest/routing/table"),
			strings.HasPrefix(uri, "/rest/ip/route"),
			strings.HasPrefix(uri, "/rest/ip/firewall/mangle"),
			strings.HasPrefix(uri, "/rest/ip/firewall/raw"),
			strings.HasPrefix(uri, "/rest/ip/firewall/filter"):
			// the report endpoints (show_objects) - empty is enough for the tests
			io.WriteString(w, `[]`)
		case uri == "/rest/system/resource":
			if f.failResource {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":500,"message":"Internal Server Error"}`)
				return
			}
			io.WriteString(w, resourceJSON)
		default:
			http.NotFound(w, r)
		}
	}
}

func (f *routerFake) snapshot() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// sequence renders the pushes and runs as "push:<name>" / "run:<name>", in the
// order they happened - enough to assert that every script is uploaded right
// before it is started and that the stages follow each other.
func sequence(calls []call) []string {
	var seq []string
	for _, c := range calls {
		switch {
		case c.method == http.MethodPatch || c.method == http.MethodPut:
			var p struct {
				Name string `json:"name"`
			}
			if err := json.Unmarshal([]byte(c.body), &p); err == nil {
				seq = append(seq, "push:"+p.Name)
			}
		case c.method == http.MethodPost && c.uri == "/rest/system/script/run":
			var p struct {
				Number string `json:"number"`
			}
			if err := json.Unmarshal([]byte(c.body), &p); err == nil {
				seq = append(seq, "run:"+strings.TrimPrefix(p.Number, "*"))
			}
		}
	}
	return seq
}

func pushes(calls []call) []string {
	var names []string
	for _, s := range sequence(calls) {
		if strings.HasPrefix(s, "push:") {
			names = append(names, strings.TrimPrefix(s, "push:"))
		}
	}
	return names
}

// writeCalls returns the requests that would change the router.
func writeCalls(calls []call) []call {
	var out []call
	for _, c := range calls {
		if c.method != http.MethodGet {
			out = append(out, c)
		}
	}
	return out
}

func testConfig(rawURL string) config.Config {
	cfg := config.Default("/tmp/.env")
	cfg.Found = true // behave like a real run that read the file
	cfg.Host = strings.TrimPrefix(rawURL, "http://")
	cfg.User = "admin"
	cfg.Pass = "admin"
	return cfg
}

// testRouting is the routed-resource configuration of the modes tests: one
// service with every kind of resource and one acceptance check.
func testRouting() *routing.Config {
	return &routing.Config{
		Router: routing.Router{Table: "vpn", DstList: "vpn-dst", StageList: "vpn-stage"},
		Services: []routing.Service{{
			Name:      "test",
			List:      "vpn-test",
			Sources:   []string{"https://example.com/test.txt"},
			Hosts:     []string{"test.example.com"},
			Wildcards: []string{"*.test.example.com"},
		}},
		Tests: []routing.Test{{
			Name: "test", URL: "https://example.com/robots.txt",
			Marker: "User-agent", MinSize: 10,
		}},
	}
}

// The three stages must run in the bash order: push the script, start it, and only
// then move on to the next one; the report comes last.
func TestUpdateOrderAndOutput(t *testing.T) {
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Update(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Update: %v\n%s", err, buf.String())
	}

	wantSeq := "push:vpn-ips-update,run:vpn-ips-update," +
		"push:vpn-ips-apply,run:vpn-ips-apply," +
		"push:vpn-dst-build,run:vpn-dst-build," +
		"push:vpn-host-sync,run:vpn-host-sync"
	if got := strings.Join(sequence(fake.snapshot()), ","); got != wantSeq {
		t.Errorf("operation sequence = %s, want %s", got, wantSeq)
	}

	out := buf.String()
	for _, want := range []string{
		"== Refresh IP lists (vpn-ips-update) ==",
		"  RouterOS script 'vpn-ips-update' updated\n",
		"   stage 1/3 vpn-ips-update finished in ",
		"  RouterOS script 'vpn-ips-apply' updated\n",
		"   stage 2/3 vpn-ips-apply finished in ",
		"  RouterOS script 'vpn-dst-build' updated\n",
		"   stage 3/3 vpn-dst-build finished in ",
		"  RouterOS script 'vpn-host-sync' updated\n",
		"   vpn-host-sync finished in ",
		"== Address lists ==",
		"== Router log (vpn-*) ==",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}

	calls := fake.snapshot()
	if last := calls[len(calls)-1]; last.uri != "/rest/log" {
		t.Errorf("last request = %s %s, want GET /rest/log", last.method, last.uri)
	}
}

// A failing stage 1 must stop the update, print the bash lines and return
// ErrFailed, so the caller exits 1 without adding a message.
func TestUpdateStage1Failure(t *testing.T) {
	fake := &routerFake{failRun: map[string]string{
		config.UpdateScript: `{"error":400,"message":"Bad Request","detail":"Session closed"}`,
	}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	err := Update(&buf, testConfig(srv.URL), testRouting())
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("Update error = %v, want ErrFailed", err)
	}

	out := buf.String()
	for _, want := range []string{
		"RouterOS script 'vpn-ips-update' failed",
		"Session closed",
		"IP lists NOT staged - see the error above",
		"if this followed --setup the lists are empty now - run --update again",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}

	if got := pushes(fake.snapshot()); len(got) != 1 || got[0] != config.UpdateScript {
		t.Errorf("pushed %v, want only %s", got, config.UpdateScript)
	}
	if strings.Contains(out, "== Address lists ==") {
		t.Error("the report must not be printed after a failed stage")
	}
}

// The wildcard top-up is best effort: its failure is a warning and --update still
// succeeds, exactly like in bash.
func TestUpdateWildcardWarning(t *testing.T) {
	fake := &routerFake{failRun: map[string]string{
		config.SyncScript: `{"error":500,"message":"Internal Server Error"}`,
	}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Update(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Update: %v", err)
	}

	out := buf.String()
	if !strings.Contains(out, "wildcard hostnames NOT synced (the IP lists themselves are up to date)") {
		t.Errorf("warning missing:\n%s", out)
	}
	if strings.Contains(out, "vpn-host-sync finished in") {
		t.Error("the timing line must not be printed for a failed top-up")
	}
	if !strings.Contains(out, "== Address lists ==") {
		t.Error("the report must still be printed")
	}
}
