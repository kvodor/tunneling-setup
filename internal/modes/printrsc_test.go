package modes

import (
	"bytes"
	"strings"
	"testing"

	"miktunnel/internal/config"
)

func standConfig() config.Config {
	cfg := config.Default("/tmp/.env")
	cfg.User = "admin"
	cfg.Pass = "admin"
	return cfg
}

func TestPrintRSCLayout(t *testing.T) {
	var buf bytes.Buffer
	if err := PrintRSC(&buf, standConfig(), testRouting()); err != nil {
		t.Fatalf("PrintRSC: %v", err)
	}
	out := buf.String()

	if n := strings.Count(out, "########## "); n != 5 {
		t.Errorf("section headers = %d, want 5", n)
	}
	for _, name := range []string{"vpn-setup", "vpn-ips-update", "vpn-ips-apply", "vpn-dst-build", "vpn-host-sync"} {
		if !strings.Contains(out, "########## "+name+" (RouterOS) ##########\n") {
			t.Errorf("header for %s missing", name)
		}
	}
	if !strings.Contains(out, "\n\n########## vpn-ips-update (RouterOS) ##########") {
		t.Error("no blank line between the blocks")
	}
	if !strings.HasSuffix(out, "\n") || strings.HasSuffix(out, "\n\n") {
		t.Error("output must end with exactly one newline")
	}
}
