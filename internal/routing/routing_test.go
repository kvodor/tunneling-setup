package routing

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// defaultConfig loads the configuration shipped in the repository.
func defaultConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load(filepath.Join("..", "..", "routing.yml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func TestLoadDefault(t *testing.T) {
	cfg := defaultConfig(t)

	if cfg.Version != Version {
		t.Errorf("Version = %d, want %d", cfg.Version, Version)
	}
	if got, want := len(cfg.Services), 6; got != want {
		t.Fatalf("%d services, want %d", got, want)
	}

	wantLists := []string{"vpn-youtube", "vpn-instagram", "vpn-telegram", "vpn-linkedin", "vpn-x", "vpn-extra", "vpn-dst", "vpn-stage"}
	if got := cfg.Lists(); !reflect.DeepEqual(got, wantLists) {
		t.Errorf("Lists() = %v, want %v", got, wantLists)
	}

	if got, want := len(cfg.Sources()), 10; got != want {
		t.Errorf("%d sources, want %d", got, want)
	}
	if got := cfg.Sources()[0]; got != "vpn-youtube|https://raw.githubusercontent.com/ipverse/asn-ip/master/as/15169/ipv4-aggregated.txt" {
		t.Errorf("first source = %q", got)
	}

	// 31 hostnames + 3 wildcards
	hosts := cfg.Hosts()
	if got, want := len(hosts), 34; got != want {
		t.Fatalf("%d hosts, want %d: %v", got, want, hosts)
	}
	if hosts[0] != "vpn-linkedin|linkedin.com" {
		t.Errorf("first host = %q", hosts[0])
	}
	if hosts[len(hosts)-1] != "vpn-extra|*.guitar-pro.eu" {
		t.Errorf("last host = %q", hosts[len(hosts)-1])
	}

	wantWild := []string{"vpn-x|*.x.com", "vpn-extra|*.3ds.modirum.com", "vpn-extra|*.guitar-pro.eu"}
	if got := cfg.Wildcards(); !reflect.DeepEqual(got, wantWild) {
		t.Errorf("Wildcards() = %v, want %v", got, wantWild)
	}

	if got, want := len(cfg.CleanupLists()), len(wantLists)+len(LegacyLists); got != want {
		t.Errorf("%d cleanup lists, want %d", got, want)
	}

	if got, want := len(cfg.Tests), 11; got != want {
		t.Fatalf("%d tests, want %d", got, want)
	}
	if got := cfg.Tests[7].AcceptedCodes(); !reflect.DeepEqual(got, []string{"200", "403"}) {
		t.Errorf("cardinal codes = %v", got)
	}
	if got := cfg.Tests[0].AcceptedCodes(); !reflect.DeepEqual(got, []string{"200"}) {
		t.Errorf("default codes = %v, want [200]", got)
	}
}

func TestValidateErrors(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"version", func(c *Config) { c.Version = 2 }, "version:"},
		{"no services", func(c *Config) { c.Services = nil }, "services:"},
		{"no tests", func(c *Config) { c.Tests = nil }, "tests:"},
		{"reserved list", func(c *Config) { c.Services[0].List = c.Router.DstList }, "reserved"},
		{"duplicate list", func(c *Config) { c.Services[1].List = c.Services[0].List }, "already used"},
		{"legacy list", func(c *Config) { c.Services[0].List = "toVPN" }, "legacy"},
		{"empty service", func(c *Config) {
			c.Services[0].Sources, c.Services[0].Hosts, c.Services[0].Wildcards = nil, nil, nil
		}, "nothing to put"},
		{"http source", func(c *Config) { c.Services[0].Sources[0] = "http://example.com/list.txt" }, "https"},
		{"quoted source", func(c *Config) { c.Services[0].Sources[0] = "https://example.com/\"x\".txt" }, "quotes"},
		{"wildcard in hosts", func(c *Config) {
			c.Services[4].Hosts = append(c.Services[4].Hosts, "*.example.com")
		}, "wildcard"},
		{"bad host", func(c *Config) { c.Services[4].Hosts = append(c.Services[4].Hosts, "bad host") }, "hostname"},
		{"bad zone", func(c *Config) {
			c.Services[4].Wildcards = append(c.Services[4].Wildcards, "example.com")
		}, "wildcard"},
		{"bad time", func(c *Config) { c.Schedule.Refresh = "4:30" }, "schedule.refresh"},
		{"bad interval", func(c *Config) { c.Schedule.WildcardSync = "5 minutes" }, "schedule.wildcard_sync"},
		{"bad subnet", func(c *Config) { c.Router.LANSubnet = "192.168.88.0" }, "lan_subnet"},
		{"bad gateway", func(c *Config) { c.Router.TunnelGW = "rpi" }, "tunnel_gw"},
		{"same names", func(c *Config) { c.Router.Table = c.Router.DstList }, "must be different"},
		{"bad url", func(c *Config) { c.Tests[0].URL = "ftp://example.com" }, "https URL"},
		{"bad min size", func(c *Config) { c.Tests[0].MinSize = 0 }, "min_size"},
		{"bad code", func(c *Config) { c.Tests[7].Codes = []string{"OK"} }, "status code"},
		{"duplicate test name", func(c *Config) { c.Tests[1].Name = c.Tests[0].Name }, "used twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := defaultConfig(t)
			tt.mutate(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate() = nil, want an error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestLoadUnknownField(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "routing.yml"))
	if err != nil {
		t.Fatalf("read routing.yml: %v", err)
	}
	path := filepath.Join(t.TempDir(), "routing.yml")
	if err := os.WriteFile(path, append(src, []byte("\nbogus: 1\n")...), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := Load(path); err == nil {
		t.Fatal("an unknown field must be an error")
	} else if !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error %q does not mention the unknown field", err)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.yml")); err == nil {
		t.Fatal("a missing file must be an error")
	} else if !strings.Contains(err.Error(), "routing.example.yml") {
		t.Errorf("error %q does not hint at routing.example.yml", err)
	}
}

// Marshal must round-trip: the --print-config output can be loaded back and the
// normalized YAML stays stable.
func TestRoundTrip(t *testing.T) {
	cfg := defaultConfig(t)
	first, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	again := &Config{}
	if err := yaml.Unmarshal(first, again); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if err := again.Validate(); err != nil {
		t.Fatalf("Validate after round-trip: %v", err)
	}

	second, err := yaml.Marshal(again)
	if err != nil {
		t.Fatalf("Marshal again: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("the YAML output is not stable:\n--- first\n%s\n--- second\n%s", first, second)
	}
}

func TestResolvePath(t *testing.T) {
	t.Run("explicit path wins", func(t *testing.T) {
		got, err := ResolvePath("/tmp/other.yml")
		if err != nil || got != "/tmp/other.yml" {
			t.Fatalf("ResolvePath = %q, %v", got, err)
		}
	})
	t.Run("CONFIG_FILE", func(t *testing.T) {
		t.Setenv("CONFIG_FILE", "/tmp/from-env.yml")
		got, err := ResolvePath("")
		if err != nil || got != "/tmp/from-env.yml" {
			t.Fatalf("ResolvePath = %q, %v", got, err)
		}
	})
	t.Run("default next to the binary", func(t *testing.T) {
		t.Setenv("CONFIG_FILE", "")
		got, err := ResolvePath("")
		if err != nil {
			t.Fatalf("ResolvePath: %v", err)
		}
		if filepath.Base(got) != DefaultFileName {
			t.Errorf("ResolvePath = %q, want .../%s", got, DefaultFileName)
		}
	})
}
