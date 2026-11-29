package modes

import (
	"bytes"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"miktunnel/internal/config"
)

// resourceJSON is what /system/resource returns on the stand, reduced to the
// fields the preflight prints.
const resourceJSON = `{"board-name":"RB2011UiAS-2HnD","version":"7.24.2 (stable)","uptime":"2d19h27m12s"}`

// stubPing replaces the gateway check (the tests must not ping the real stand).
func stubPing(t *testing.T, reachable, available bool) {
	t.Helper()
	old := pingGateway
	pingGateway = func(string) (bool, bool) { return reachable, available }
	t.Cleanup(func() { pingGateway = old })
}

// The whole --setup cycle in the bash order: preflight, five pushes, vpn-setup,
// then the update stages.
func TestSetupOrderAndOutput(t *testing.T) {
	stubPing(t, true, true)
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Setup(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Setup: %v\n%s", err, buf.String())
	}

	wantSeq := "push:vpn-ips-update,push:vpn-ips-apply,push:vpn-dst-build,push:vpn-host-sync,push:vpn-setup," +
		"run:vpn-setup," +
		"push:vpn-ips-update,run:vpn-ips-update," +
		"push:vpn-ips-apply,run:vpn-ips-apply," +
		"push:vpn-dst-build,run:vpn-dst-build," +
		"push:vpn-host-sync,run:vpn-host-sync"
	if got := strings.Join(sequence(fake.snapshot()), ","); got != wantSeq {
		t.Errorf("operation sequence = %s, want %s", got, wantSeq)
	}

	out := buf.String()
	for _, want := range []string{
		"== Preflight ==",
		"   env file: /tmp/.env\n",
		"   router: RB2011UiAS-2HnD | RouterOS 7.24.2 (stable) | uptime 2d19h27m12s\n",
		"   tunnel gateway 192.168.88.186 reachable\n",
		"== Push RouterOS scripts ==",
		"  RouterOS script 'vpn-setup' updated\n",
		"== Apply configuration (vpn-setup) ==",
		"   vpn-setup finished\n",
		"== Refresh IP lists (vpn-ips-update) ==",
		"== Address lists ==",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
}

// A silent gateway is only a warning - the setup continues (bash: c_warn).
func TestSetupPingWarning(t *testing.T) {
	stubPing(t, false, true)
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Setup(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if !strings.Contains(buf.String(), "tunnel gateway 192.168.88.186 does not answer ping (continuing)") {
		t.Errorf("warning missing:\n%s", buf.String())
	}
}

// Without a ping binary the check is skipped silently (bash: command -v ping).
func TestSetupWithoutPing(t *testing.T) {
	stubPing(t, false, false)
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	if err := Setup(&buf, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if strings.Contains(buf.String(), "tunnel gateway") {
		t.Errorf("the gateway must not be mentioned without ping:\n%s", buf.String())
	}
}

// A failing vpn-setup stops the setup: no --update, no report, exit code 1.
func TestSetupStopsWhenVpnSetupFails(t *testing.T) {
	stubPing(t, true, true)
	fake := &routerFake{failRun: map[string]string{
		config.SetupScript: `{"error":400,"message":"Bad Request","detail":"expected end of command (line 12 column 1)"}`,
	}}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var buf bytes.Buffer
	err := Setup(&buf, testConfig(srv.URL), testRouting())
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("Setup error = %v, want ErrFailed", err)
	}

	out := buf.String()
	for _, want := range []string{
		"RouterOS script 'vpn-setup' failed",
		"expected end of command",
		"configuration NOT applied - see the error above",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "== Refresh IP lists") {
		t.Error("the update must not start when the configuration was not applied")
	}
	if got := pushes(fake.snapshot()); len(got) != 5 {
		t.Errorf("pushed %v, want the five scripts only", got)
	}
}

// A dry run of --setup plans the same requests in the same order and sends none of
// them: the fake router must see GET requests only.
func TestSetupDryRunPlansOnly(t *testing.T) {
	stubPing(t, true, true)
	fake := &routerFake{}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	var plan bytes.Buffer
	SetPlanner(&plan)
	defer SetPlanner(nil)

	if err := Setup(io.Discard, testConfig(srv.URL), testRouting()); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(plan.String()), "\n")
	if len(lines) != 14 { // 5 pushes + run vpn-setup + 4 x (push + run)
		t.Fatalf("planned %d request(s), want 14:\n%s", len(lines), plan.String())
	}
	if got := PlannedRequests(); got != 14 {
		t.Errorf("PlannedRequests = %d, want 14", got)
	}

	wantPrefixes := []string{
		"PATCH /system/script/*vpn-ips-update", "PATCH /system/script/*vpn-ips-apply",
		"PATCH /system/script/*vpn-dst-build", "PATCH /system/script/*vpn-host-sync",
		"PATCH /system/script/*vpn-setup",
		"POST /system/script/run",
		"PATCH /system/script/*vpn-ips-update", "POST /system/script/run",
		"PATCH /system/script/*vpn-ips-apply", "POST /system/script/run",
		"PATCH /system/script/*vpn-dst-build", "POST /system/script/run",
		"PATCH /system/script/*vpn-host-sync", "POST /system/script/run",
	}
	for i, want := range wantPrefixes {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("planned[%d] = %q, want prefix %q", i, lines[i], want)
		}
	}
	if got := writeCalls(fake.snapshot()); len(got) != 0 {
		t.Errorf("the dry run sent %d write request(s): %v", len(got), got)
	}
}

// An unreachable REST API stops the setup before anything is uploaded and prints
// the bash message (through the environment header, like the bash version).
func TestSetupStopsWhenRESTIsDown(t *testing.T) {
	stubPing(t, true, true)
	fake := &routerFake{failResource: true}
	srv := httptest.NewServer(fake.handler())
	defer srv.Close()

	cfg := testConfig(srv.URL)
	var buf bytes.Buffer
	err := Setup(&buf, cfg, testRouting())
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("Setup error = %v, want ErrFailed", err)
	}

	want := "cannot talk to the RouterOS REST API at " + cfg.REST() +
		" - check MT_HOST/MT_USER/MT_PASS in " + cfg.Path
	if !strings.Contains(buf.String(), want) {
		t.Errorf("output does not contain %q:\n%s", want, buf.String())
	}
	if got := pushes(fake.snapshot()); len(got) != 0 {
		t.Errorf("pushed %v, want nothing before a working preflight", got)
	}
}
