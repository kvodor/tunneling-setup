package modes

import (
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"miktunnel/internal/config"
)

// --cleanup pushes the vpn-cleanup script, runs it, deletes the five scripts and
// then prints the state - exactly the bash order.
func TestCleanupOrderAndOutput(t *testing.T) {
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Cleanup(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Cleanup: %v\n%s", err, buf.String())
	}

	var got []string
	for _, c := range writeCalls(fake.snapshot()) {
		got = append(got, c.method+" "+c.uri)
	}
	want := []string{
		"PATCH /rest/system/script/*vpn-cleanup",
		"POST /rest/system/script/run",
		"DELETE /rest/system/script/*vpn-ips-update",
		"DELETE /rest/system/script/*vpn-ips-apply",
		"DELETE /rest/system/script/*vpn-dst-build",
		"DELETE /rest/system/script/*vpn-host-sync",
		"DELETE /rest/system/script/*vpn-setup",
		"DELETE /rest/system/script/*vpn-cleanup",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("write sequence = %v, want %v", got, want)
	}

	out := buf.String()
	for _, line := range []string{
		"== Cleanup ==",
		"  RouterOS script 'vpn-cleanup' updated\n",
		"   router objects removed\n",
		"   RouterOS script 'vpn-ips-update' deleted\n",
		"   RouterOS script 'vpn-cleanup' deleted\n",
	} {
		if !strings.Contains(out, line) {
			t.Errorf("output does not contain %q:\n%s", line, out)
		}
	}
}

// The dry run of --cleanup plans the same eight requests and sends none.
func TestCleanupDryRun(t *testing.T) {
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var plan bytes.Buffer
	SetPlanner(&plan)
	defer SetPlanner(nil)

	if err := Cleanup(io.Discard, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(plan.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("planned %d request(s), want 8:\n%s", len(lines), plan.String())
	}
	if got := writeCalls(fake.snapshot()); len(got) != 0 {
		t.Errorf("the dry run sent %d write request(s): %v", len(got), got)
	}
}

// A script that is already gone is skipped (bash: [ -n "$id" ] && ...).
func TestCleanupSkipsMissingScript(t *testing.T) {
	fake := &routerFake{missing: map[string]bool{config.SyncScript: true}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Cleanup(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if strings.Contains(buf.String(), "vpn-host-sync' deleted") {
		t.Errorf("a missing script must not be deleted:\n%s", buf.String())
	}

	var deletes int
	for _, c := range writeCalls(fake.snapshot()) {
		if c.method == "DELETE" {
			deletes++
		}
	}
	if deletes != 5 {
		t.Errorf("%d DELETE request(s), want 5", deletes)
	}
}
