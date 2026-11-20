package ros

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"miktunnel/internal/config"
)

// newTestClient starts a fake RouterOS REST API and returns a client for it.
func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	cfg := config.Default("/tmp/.env")
	cfg.Host = strings.TrimPrefix(srv.URL, "http://")
	cfg.User = "admin"
	cfg.Pass = "secret"
	return New(cfg)
}

func TestListSendsBasicAuthAndPath(t *testing.T) {
	var method, uri, user, pass string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		method, uri = r.Method, r.URL.RequestURI()
		user, pass, _ = r.BasicAuth()
		io.WriteString(w, `[{"name":"vpn","fib":""},{"name":"main","fib":""}]`)
	})

	list, err := c.List("/routing/table")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("List returned %d entries, want 2", len(list))
	}
	if got, want := list[0]["name"], "vpn"; got != want {
		t.Errorf("list[0][name] = %v, want %v", got, want)
	}
	if method != http.MethodGet {
		t.Errorf("method = %s, want GET", method)
	}
	if uri != "/rest/routing/table" {
		t.Errorf("request URI = %q, want %q", uri, "/rest/routing/table")
	}
	if user != "admin" || pass != "secret" {
		t.Errorf("BasicAuth = %q/%q, want admin/secret", user, pass)
	}
}

func TestListWrapsSingleObject(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"name":"vpn"}`)
	})

	list, err := c.List("/routing/table")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0]["name"] != "vpn" {
		t.Fatalf("single object not wrapped: %#v", list)
	}
}

func TestListEmptyBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})

	list, err := c.List("/system/script")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("empty answer gave %d entries, want 0", len(list))
	}
}

func TestListInvalidJSON(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not json at all")
	})

	if _, err := c.List("/routing/table"); err == nil {
		t.Fatal("invalid JSON must be an error")
	}
}

func TestHTTPErrorKeepsBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":404,"message":"Not Found"}`)
	})

	_, err := c.List("/routing/table")
	if err == nil {
		t.Fatal("404 must be an error")
	}
	for _, want := range []string{"404", "Not Found"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
}

func TestGetTimeout(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		io.WriteString(w, `[]`)
	})
	c.GetTimeout = 20 * time.Millisecond

	start := time.Now()
	if _, err := c.List("/log"); err == nil {
		t.Fatal("a slow answer must hit the timeout")
	}
	if elapsed := time.Since(start); elapsed > 150*time.Millisecond {
		t.Errorf("timeout not applied, request took %s", elapsed)
	}
}

func TestCount(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.RequestURI(), "/rest/ip/firewall/address-list?list=vpn-dst"; got != want {
			t.Errorf("request URI = %q, want %q", got, want)
		}
		io.WriteString(w, `[{"address":"1.1.1.1"},{"address":"2.2.2.2"},{"address":"3.3.3.3"}]`)
	})

	n, err := c.Count("/ip/firewall/address-list?list=vpn-dst")
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if n != 3 {
		t.Fatalf("Count = %d, want 3", n)
	}
}

func TestScriptID(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got, want := r.URL.RequestURI(), "/rest/system/script?name=vpn-setup"; got != want {
			t.Errorf("URI = %q, want %q", got, want)
		}
		io.WriteString(w, `[{".id":"*ABC","name":"vpn-setup"}]`)
	})

	id, err := c.ScriptID("vpn-setup")
	if err != nil {
		t.Fatalf("ScriptID: %v", err)
	}
	if id != "*ABC" {
		t.Fatalf("ScriptID = %q, want %q", id, "*ABC")
	}
}

func TestScriptIDMissing(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[]`)
	})

	id, err := c.ScriptID("vpn-setup")
	if err != nil {
		t.Fatalf("ScriptID: %v", err)
	}
	if id != "" {
		t.Fatalf("ScriptID = %q, want empty", id)
	}
}

func TestPushScriptCreates(t *testing.T) {
	var method, path, body string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, `[]`) // the script does not exist yet
		case http.MethodPut:
			method, path = r.Method, r.URL.Path
			raw, _ := io.ReadAll(r.Body)
			body = string(raw)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{".id":"*NEW"}`)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	created, err := c.PushScript("vpn-setup", ":if (1 > 0) do={ :log info \"x\" }\r\n")
	if err != nil {
		t.Fatalf("PushScript: %v", err)
	}
	if !created {
		t.Error("created = false, want true for a missing script")
	}
	if method != http.MethodPut || path != "/rest/system/script" {
		t.Errorf("request = %s %s, want PUT /rest/system/script", method, path)
	}

	var payload map[string]string
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatalf("payload is not JSON: %v (%q)", err, body)
	}
	checks := map[string]string{
		"name":    "vpn-setup",
		"source":  ":if (1 > 0) do={ :log info \"x\" }\n", // CR stripped, as in bash
		"policy":  "ftp,read,write,policy,test",
		"comment": "vpn-tunnel: managed by mikrotik-routing",
	}
	for key, want := range checks {
		if payload[key] != want {
			t.Errorf("payload[%s] = %q, want %q", key, payload[key], want)
		}
	}
	if strings.Contains(body, `\u003e`) || strings.Contains(body, `\u003c`) {
		t.Errorf("payload is HTML-escaped, python3 does not do that: %q", body)
	}
}

func TestPushScriptUpdates(t *testing.T) {
	var method, path string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, `[{".id":"*1"}]`)
		case http.MethodPatch:
			method, path = r.Method, r.URL.Path
			io.WriteString(w, `[]`)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}
	})

	created, err := c.PushScript("vpn-setup", ":log info \"x\"\n")
	if err != nil {
		t.Fatalf("PushScript: %v", err)
	}
	if created {
		t.Error("created = true, want false for an existing script")
	}
	if method != http.MethodPatch || path != "/rest/system/script/*1" {
		t.Errorf("request = %s %s, want PATCH /rest/system/script/*1", method, path)
	}
}

func TestRunScriptSuccess(t *testing.T) {
	var runBody string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `[{".id":"*1"}]`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		runBody = string(raw)
		io.WriteString(w, `[]`)
	})

	retried, err := c.RunScript("vpn-ips-update")
	if err != nil {
		t.Fatalf("RunScript: %v", err)
	}
	if retried {
		t.Error("retried = true, want false")
	}
	if !strings.Contains(runBody, `"number":"*1"`) {
		t.Errorf("run body = %q, want the script .id", runBody)
	}
}

func TestRunScriptErrorBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `[{".id":"*1"}]`)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":400,"message":"Bad Request","detail":"Session closed"}`)
	})

	_, err := c.RunScript("vpn-ips-update")
	if err == nil {
		t.Fatal("a failing script must be an error")
	}
	for _, want := range []string{"RouterOS script 'vpn-ips-update' failed", "Session closed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err.Error(), want)
		}
	}
}

func TestRunScriptRetriesOnce(t *testing.T) {
	var bodies []string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `[{".id":"*1"}]`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":404,"message":"Not Found"}`)
			return
		}
		io.WriteString(w, `[]`)
	})
	c.RetryDelay = 0

	retried, err := c.RunScript("vpn-ips-update")
	if err != nil {
		t.Fatalf("RunScript after retry: %v", err)
	}
	if !retried {
		t.Error("retried = false, want true")
	}
	if len(bodies) != 2 {
		t.Fatalf("%d run attempts, want 2", len(bodies))
	}
	if !strings.Contains(bodies[0], `"number":"*1"`) {
		t.Errorf("first attempt = %q, want the .id", bodies[0])
	}
	if !strings.Contains(bodies[1], `"number":"vpn-ips-update"`) {
		t.Errorf("retry = %q, want the plain name", bodies[1])
	}
}

func TestRunScriptRetryAlsoFails(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `[{".id":"*1"}]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":404,"message":"Not Found"}`)
	})
	c.RetryDelay = 0

	retried, err := c.RunScript("vpn-ips-update")
	if err == nil {
		t.Fatal("both attempts failed, an error is expected")
	}
	if retried {
		t.Error("retried = true, the warning must not be printed when the retry failed too")
	}
}

func TestDryRunPlansInsteadOfSending(t *testing.T) {
	var writes int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes++
			t.Errorf("dry run sent %s %s", r.Method, r.URL.Path)
			return
		}
		io.WriteString(w, `[]`)
	})

	var plan bytes.Buffer
	c.DryRun = &plan

	created, err := c.PushScript("vpn-setup", ":log info \"x\"\n")
	if err != nil {
		t.Fatalf("PushScript: %v", err)
	}
	if !created {
		t.Error("created = false, want true (the script does not exist)")
	}
	if _, err := c.RunScript("vpn-setup"); err != nil {
		t.Fatalf("RunScript: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(plan.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("planned %d requests, want 2:\n%s", len(lines), plan.String())
	}
	if !strings.HasPrefix(lines[0], "PUT /system/script digest=") {
		t.Errorf("first planned request = %q, want PUT /system/script", lines[0])
	}
	if !strings.HasPrefix(lines[1], "POST /system/script/run digest=") {
		t.Errorf("second planned request = %q, want POST /system/script/run", lines[1])
	}
	if c.Planned != 2 {
		t.Errorf("Planned = %d, want 2", c.Planned)
	}
	if writes != 0 {
		t.Errorf("%d write request(s) reached the server", writes)
	}
}

// The digest must not depend on how the JSON was formatted: the bash version
// builds the payload with python3 (spaces after ':' and ','), the Go version with
// encoding/json (compact). Only the payload itself matters.
func TestBodyDigestIgnoresFormatting(t *testing.T) {
	goStyle := bodyDigest([]byte(`{"name":"x","source":"s"}`))
	pythonStyle := bodyDigest([]byte(`{"source": "s", "name": "x"}`))
	if goStyle != pythonStyle {
		t.Fatalf("digest depends on the formatting: %s vs %s", goStyle, pythonStyle)
	}
	if len(goStyle) != 12 {
		t.Fatalf("digest %q is not 12 hex characters", goStyle)
	}
}

func TestDecodeListKeepsNumbers(t *testing.T) {
	list, err := decodeList([]byte(`[{"run-count":26,"ratio":1.5}]`))
	if err != nil {
		t.Fatalf("decodeList: %v", err)
	}
	if got := list[0]["run-count"]; got == nil || got.(interface{ String() string }).String() != "26" {
		t.Fatalf("number not preserved: %#v", got)
	}
}
