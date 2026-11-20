package modes

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/ros"
)

// userAgent is what the bash version sends (curl -A).
const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64)"

// Check is one acceptance test (the arguments of bash run_test).
type Check struct {
	Name    string
	URL     string
	Marker  string
	MinSize int
	Codes   []string // accepted HTTP codes, nil means 200 only
}

// checks is the list from bash main_test, in the same order.
var checks = []Check{
	{"youtube", "https://www.youtube.com/", "youtube", 20000, nil},
	{"googlevideo", "https://redirector.googlevideo.com/report_mapping", "", 100, nil},
	{"instagram", "https://www.instagram.com/", "instagram", 20000, nil},
	{"cdninstagram", "https://static.cdninstagram.com/robots.txt", "", 100, nil},
	{"linkedin", "https://www.linkedin.com/legal/user-agreement", "linkedin", 20000, nil},
	{"telegram", "https://telegram.org/", "telegram", 5000, nil},
	{"tme", "https://t.me/telegram", "telegram", 2000, nil},
	{"cardinal", "https://client.cardinaltrusted.com/", "", 100, []string{"200", "403"}},
	{"modirum", "https://acs.3ds.modirum.com/robots.txt", "User-agent", 10, nil},
	{"guitarpro", "https://assets-wp.guitar-pro.eu/robots.txt", "User-agent", 10, nil},
}

// Test runs the acceptance checks from this host (bash: main_test) and returns the
// number of failed checks - that number is the exit code of the bash script too.
func Test(w io.Writer, cfg config.Config) (int, error) {
	p := report.Printer{W: w}
	client := newClient(cfg)

	dst, err := loadDST(client, cfg.DstList)
	if err != nil {
		return 0, err
	}

	p.Hdr("Tunnel destination list")
	fmt.Fprintf(w, "   vpn-dst entries: %d\n", len(dst))
	p.Hdr("Acceptance tests (https from this host)")

	fails := 0
	for _, check := range checks {
		if !runTest(p, dst, check) {
			fails++
		}
	}
	fmt.Fprintln(w)
	if fails == 0 {
		p.OK("all acceptance tests PASSED")
	} else {
		p.Err("%d acceptance test(s) FAILED", fails)
	}
	return fails, nil
}

// loadDST reads the union address list (bash: load_dst). A bare address means /32:
// RouterOS stores a single-host entry without the mask.
func loadDST(client *ros.Client, list string) ([]netip.Prefix, error) {
	entries, err := client.List("/ip/firewall/address-list?list=" + list)
	if err != nil {
		return nil, err
	}
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, e := range entries {
		s, _ := e["address"].(string)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			prefixes = append(prefixes, p)
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			prefixes = append(prefixes, netip.PrefixFrom(a, a.BitLen()))
		}
	}
	return prefixes, nil
}

// runTest performs one check and prints the bash line:
//
//	PASS https://… 200 871440 B 74.125.131.198 in vpn-dst marker ok
func runTest(p report.Printer, dst []netip.Prefix, check Check) bool {
	code, size, ip, body := fetch(check.URL)

	codes := check.Codes
	if len(codes) == 0 {
		codes = []string{"200"}
	}
	var reasons []string

	codeOK := false
	for _, c := range codes {
		if c == code {
			codeOK = true
		}
	}
	if !codeOK {
		reasons = append(reasons, "http-"+code)
	}
	if size < check.MinSize {
		reasons = append(reasons, fmt.Sprintf("size<%d", check.MinSize))
	}

	marker := ""
	if check.Marker != "" {
		// curl's grep -qi: case-insensitive search
		if strings.Contains(strings.ToLower(string(body)), strings.ToLower(check.Marker)) {
			marker = "marker ok"
		} else {
			marker = "marker MISSING"
			reasons = append(reasons, "marker")
		}
	}

	tunnel := "no remote ip"
	if ip != "" && ip != "0.0.0.0" {
		if ipInDST(dst, ip) {
			tunnel = "in vpn-dst"
		} else {
			tunnel = "NOT in vpn-dst"
			reasons = append(reasons, "not-tunnelled")
		}
	} else {
		reasons = append(reasons, "no-ip")
	}

	verdict := "PASS"
	suffix := ""
	if len(reasons) > 0 {
		verdict = "FAIL"
		suffix = " [" + strings.Join(reasons, " ") + "]"
	}

	fmt.Fprintf(p.W, "   %-4s %-52s %-4s %8d B  %-15s %-14s %s%s\n",
		verdict, check.URL, code, size, ip, tunnel, marker, suffix)
	return verdict == "PASS"
}

// ipInDST reports whether ip is covered by the union list.
func ipInDST(dst []netip.Prefix, ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	for _, p := range dst {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// fetch performs the request and returns what bash takes from curl: the HTTP code
// ("000" on a transport error), the body size and the remote IP. Redirects are not
// followed (curl without -L) and the connection is closed after the request.
func fetch(url string) (code string, size int, ip string, body []byte) {
	var remote string
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn == nil {
				return
			}
			if host, _, err := net.SplitHostPort(info.Conn.RemoteAddr().String()); err == nil {
				remote = host
			}
		},
	}

	req, err := http.NewRequestWithContext(
		httptrace.WithClientTrace(context.Background(), trace), http.MethodGet, url, nil)
	if err != nil {
		return "000", 0, "", nil
	}
	req.Header.Set("User-Agent", userAgent)
	req.Close = true // curl: -H 'Connection: close'

	client := &http.Client{
		Timeout:   40 * time.Second, // curl: --max-time 40
		Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	resp, err := client.Do(req)
	if err != nil {
		return "000", 0, "", nil
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return strconv.Itoa(resp.StatusCode), 0, remote, nil
	}
	return strconv.Itoa(resp.StatusCode), len(data), remote, data
}
