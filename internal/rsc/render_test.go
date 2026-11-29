package rsc

import (
	"strings"
	"testing"

	"miktunnel/internal/config"
	"miktunnel/internal/routing"
)

// standConfig is the configuration with the stand defaults plus the credentials,
// which do not appear in the texts.
func standConfig() config.Config {
	cfg := config.Default("/tmp/.env")
	cfg.User = "admin"
	cfg.Pass = "admin"
	return cfg
}

// testRouting is the routed-resource configuration of the render tests. Only the
// resources are set, so a missing or hard-coded value is easy to spot.
func testRouting() *routing.Config {
	return &routing.Config{
		Router: routing.Router{Table: "vpn", DstList: "vpn-dst", StageList: "vpn-stage"},
		Services: []routing.Service{
			{
				Name:      "first",
				List:      "vpn-first",
				Sources:   []string{"https://example.com/first.txt"},
				Hosts:     []string{"first.example.com"},
				Wildcards: []string{"*.first.example.com"},
			},
			{
				Name:    "second",
				List:    "vpn-second",
				Sources: []string{"https://example.com/second.txt"},
				Hosts:   []string{"second.example.com"},
			},
		},
	}
}

func TestRenderStripsCR(t *testing.T) {
	got := render(":local LAN \"x\"\r\n# vpn-dst\r\n", standConfig(), testRouting())
	if strings.ContainsRune(got, '\r') {
		t.Fatalf("CR left in %q", got)
	}
}

func TestRenderSubstitutions(t *testing.T) {
	cfg := config.Default("/tmp/.env")
	cfg.LANSubnet = "10.99.0.0/24"
	cfg.TunnelGW = "10.99.0.254"
	cfg.Table = "tbl-test"
	cfg.DstList = "dst-test"
	cfg.StageList = "stage-test"
	cfg.SchedTime = "05:15:00"
	cfg.SyncInterval = "7m"

	tests := []struct {
		name string
		in   string
		want string
	}{
		{"LAN", `:local LAN "192.168.88.0/24"`, `:local LAN "10.99.0.0/24"`},
		{"GW", `:local GW  "192.168.88.186"`, `:local GW  "10.99.0.254"`},
		{"TBL", `:local TBL "vpn"`, `:local TBL "tbl-test"`},
		{"DST with extra spaces", `:local DST   "vpn-dst"`, `:local DST   "dst-test"`},
		{"STAGE", `:local STAGE "vpn-stage"`, `:local STAGE "stage-test"`},
		{"stage list in use", `add list=vpn-stage`, `add list=stage-test`},
		{"routing-table", `find where routing-table="vpn"`, `find where routing-table="tbl-test"`},
		{"table name", `remove [find where name="vpn"]`, `remove [find where name="tbl-test"]`},
		{"start-time", `interval=1d start-time=04:30:00`, `interval=1d start-time=05:15:00`},
		{"sync interval", `interval=5m`, `interval=7m`},
		{"comments are rewritten too", `# vpn-dst is the union list`, `# dst-test is the union list`},
		{"untouched line", `:local FN "vpn-dl.txt"`, `:local FN "vpn-dl.txt"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := render(tt.in, cfg, testRouting()); got != tt.want {
				t.Errorf("render(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderUnknownName(t *testing.T) {
	if _, err := Render("no-such-script", standConfig(), testRouting()); err == nil {
		t.Fatal("Render of an unknown name must fail")
	}
}

// Every resource array must come from routing.yml: no list, source, hostname or
// wildcard may be baked into the embedded texts.
func TestRenderResourceArrays(t *testing.T) {
	cfg := standConfig()
	routes := testRouting()

	tests := []struct {
		script string
		want   []string
	}{
		{
			"vpn-setup",
			[]string{`:local LISTS {"vpn-first";"vpn-second";"vpn-dst";"vpn-stage"}`},
		},
		{
			"vpn-ips-update",
			[]string{
				`:local LISTS {"vpn-first";"vpn-second"}`,
				`:local SRCS {"vpn-first|https://example.com/first.txt";"vpn-second|https://example.com/second.txt"}`,
				`:local HOSTS {"vpn-first|first.example.com";"vpn-first|*.first.example.com";"vpn-second|second.example.com"}`,
				`:local FAILED ";"`,
			},
		},
		{
			"vpn-ips-apply",
			[]string{
				`:local LISTS {"vpn-first";"vpn-second"}`,
				`:foreach e in=[/ip firewall address-list find where comment~"AUTO:"] do={`,
			},
		},
		{
			"vpn-dst-build",
			[]string{
				`:local LISTS {"vpn-first";"vpn-second"}`,
				`comment="AUTO:vpn-dst"`,
			},
		},
		{
			"vpn-host-sync",
			[]string{`:local WILD {"vpn-first|*.first.example.com"}`},
		},
		{
			"vpn-cleanup",
			[]string{
				`"vpn-first";"vpn-second";"vpn-dst";"vpn-stage";"toVPN"`,
				`:local stale [/ip firewall address-list find where comment~"AUTO:"]`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			text, err := Render(tt.script, cfg, routes)
			if err != nil {
				t.Fatalf("Render: %v", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("%s does not contain %q:\n%s", tt.script, want, text)
				}
			}
			if strings.Contains(text, "{{") {
				t.Errorf("%s still contains a placeholder:\n%s", tt.script, text)
			}
		})
	}
}

// The union and staging list names come from the stand (.env), not from the
// routing file, so an override must be visible in the generated arrays.
func TestRenderUnionAndStageFromEnv(t *testing.T) {
	cfg := standConfig()
	cfg.DstList = "dst-test"
	cfg.StageList = "stage-test"

	text, err := Render("vpn-setup", cfg, testRouting())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := `:local LISTS {"vpn-first";"vpn-second";"dst-test";"stage-test"}`
	if !strings.Contains(text, want) {
		t.Errorf("LISTS does not use the .env names, want %q:\n%s", want, text)
	}
}

// A script must never be rendered without resources: that would silently clear
// the managed lists on the router.
func TestRenderRequiresRouting(t *testing.T) {
	if _, err := Render("vpn-setup", standConfig(), nil); err == nil {
		t.Fatal("Render without routing configuration must fail")
	}
}

// Resource names come from routing.yml verbatim: the .env replacement pass must
// not rewrite them, even if they contain a stand default as a substring.
func TestRenderKeepsResourceNamesVerbatim(t *testing.T) {
	routes := testRouting()
	routes.Services[0].List = "vpn-stage-extra"
	routes.Services[0].Hosts = []string{"vpn-dst.example.com"}

	text, err := Render("vpn-ips-update", standConfig(), routes)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	for _, want := range []string{`"vpn-stage-extra|https://example.com/first.txt"`, `"vpn-stage-extra|vpn-dst.example.com"`} {
		if !strings.Contains(text, want) {
			t.Errorf("routing.yml value was rewritten, missing %q:\n%s", want, text)
		}
	}
}
