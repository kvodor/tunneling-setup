package modes

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/ros"
	"miktunnel/internal/routing"
)

func dstContaining(addr string) []netip.Prefix {
	a := netip.MustParseAddr(addr)
	return []netip.Prefix{netip.PrefixFrom(a, a.BitLen())}
}

func TestRunTestPasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q, want %q", got, userAgent)
		}
		_, _ = io.WriteString(w, strings.Repeat("youtube ", 20))
	}))
	defer srv.Close()

	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if !runTest(p, dstContaining("127.0.0.1"), routing.Test{Name: "t", URL: srv.URL, Marker: "youtube", MinSize: 10}) {
		t.Fatalf("check failed:\n%s", buf.String())
	}
	for _, want := range []string{"   PASS ", srv.URL, "in vpn-dst", "marker ok"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output %q does not contain %q", buf.String(), want)
		}
	}
}

func TestRunTestAcceptedCodes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, strings.Repeat("x", 200))
	}))
	defer srv.Close()

	// default: only 200 is accepted
	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if runTest(p, dstContaining("127.0.0.1"), routing.Test{URL: srv.URL}) {
		t.Fatalf("403 must fail without an explicit allowance:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "http-403") {
		t.Errorf("reason http-403 missing:\n%s", buf.String())
	}

	// client.cardinaltrusted.com answers a plain GET with 403 by design
	buf.Reset()
	if !runTest(p, dstContaining("127.0.0.1"), routing.Test{URL: srv.URL, Codes: []string{"200", "403"}}) {
		t.Fatalf("403 must pass when listed:\n%s", buf.String())
	}
}

func TestRunTestSizeAndMarker(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "short")
	}))
	defer srv.Close()

	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if runTest(p, dstContaining("127.0.0.1"), routing.Test{URL: srv.URL, MinSize: 100, Marker: "youtube"}) {
		t.Fatalf("short body without marker must fail:\n%s", buf.String())
	}
	for _, want := range []string{"size<100", "marker MISSING", "marker"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output does not contain %q:\n%s", want, buf.String())
		}
	}
}

func TestRunTestNotTunnelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 200))
	}))
	defer srv.Close()

	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if runTest(p, nil, routing.Test{URL: srv.URL}) {
		t.Fatalf("an address outside vpn-dst must fail:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "NOT in vpn-dst") || !strings.Contains(buf.String(), "not-tunnelled") {
		t.Errorf("tunnel verdict missing:\n%s", buf.String())
	}
}

// curl is called without -L: a redirect must not be followed.
func TestRunTestDoesNotFollowRedirects(t *testing.T) {
	followed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			followed++
			_, _ = io.WriteString(w, strings.Repeat("x", 200))
			return
		}
		http.Redirect(w, r, "/big", http.StatusFound)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if runTest(p, dstContaining("127.0.0.1"), routing.Test{URL: srv.URL, MinSize: 10}) {
		t.Fatalf("a 302 must not pass:\n%s", buf.String())
	}
	if followed != 0 {
		t.Errorf("the redirect was followed (%d request(s) to /big)", followed)
	}
	if !strings.Contains(buf.String(), "http-302") {
		t.Errorf("http-302 reason missing:\n%s", buf.String())
	}
}

func TestRunTestConnectionRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	var buf bytes.Buffer
	p := report.Printer{W: &buf}
	if runTest(p, dstContaining("127.0.0.1"), routing.Test{URL: url, MinSize: 10}) {
		t.Fatalf("an unreachable URL must fail:\n%s", buf.String())
	}
	for _, want := range []string{"000", "no remote ip", "http-000", "no-ip"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output does not contain %q:\n%s", want, buf.String())
		}
	}
}

// The acceptance list is configuration, not code: Test must run exactly the
// checks routing.yml supplies, in order.
func TestUsesConfiguredChecks(t *testing.T) {
	checkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "User-agent: *\nDisallow: /private\n")
	}))
	defer checkSrv.Close()

	routerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"address":"127.0.0.1"}]`)
	}))
	defer routerSrv.Close()

	cfg := config.Default("/tmp/.env")
	cfg.Host = strings.TrimPrefix(routerSrv.URL, "http://")
	cfg.User, cfg.Pass = "admin", "admin"

	routes := &routing.Config{Tests: []routing.Test{
		{Name: "first", URL: checkSrv.URL, Marker: "User-agent", MinSize: 10},
		{Name: "second", URL: checkSrv.URL, MinSize: 10},
	}}

	var buf bytes.Buffer
	fails, err := Test(&buf, cfg, routes)
	if err != nil {
		t.Fatalf("Test: %v", err)
	}
	if fails != 0 {
		t.Fatalf("%d check(s) failed:\n%s", fails, buf.String())
	}
	if got := strings.Count(buf.String(), "PASS "); got != 2 {
		t.Errorf("%d PASS line(s), want 2:\n%s", got, buf.String())
	}
}

func TestIPInDST(t *testing.T) {
	dst := []netip.Prefix{
		netip.MustParsePrefix("10.1.0.0/16"),
		netip.MustParsePrefix("192.0.2.7/32"),
	}
	if !ipInDST(dst, "10.1.2.3") || !ipInDST(dst, "192.0.2.7") {
		t.Error("covered addresses are not recognised")
	}
	if ipInDST(dst, "10.2.0.1") || ipInDST(dst, "not-an-ip") {
		t.Error("uncovered or invalid addresses must not match")
	}
}

// RouterOS stores a single host in an address list without the mask.
func TestLoadDSTBareAddress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `[{"address":"192.0.2.7"},{"address":"10.1.2.0/24"}]`)
	}))
	defer srv.Close()

	cfg := config.Default("/tmp/.env")
	cfg.Host = strings.TrimPrefix(srv.URL, "http://")
	cfg.User, cfg.Pass = "admin", "admin"

	dst, err := loadDST(ros.New(cfg), "vpn-dst")
	if err != nil {
		t.Fatalf("loadDST: %v", err)
	}
	if len(dst) != 2 {
		t.Fatalf("%d prefixes, want 2: %v", len(dst), dst)
	}
	if !ipInDST(dst, "192.0.2.7") {
		t.Errorf("bare address was not turned into /32: %v", dst)
	}
	if !ipInDST(dst, "10.1.2.200") {
		t.Errorf("prefix was not parsed: %v", dst)
	}
}
