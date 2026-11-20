package rsc

import (
	"strings"
	"testing"

	"miktunnel/internal/config"
)

// standConfig is the configuration with the stand defaults plus the credentials,
// which do not appear in the texts.
func standConfig() config.Config {
	cfg := config.Default("/tmp/.env")
	cfg.User = "admin"
	cfg.Pass = "admin"
	return cfg
}

func TestRenderStripsCR(t *testing.T) {
	got := render(":local LAN \"x\"\r\n# vpn-dst\r\n", standConfig())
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
			if got := render(tt.in, cfg); got != tt.want {
				t.Errorf("render(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRenderUnknownName(t *testing.T) {
	if _, err := Render("no-such-script", standConfig()); err == nil {
		t.Fatal("Render of an unknown name must fail")
	}
}
