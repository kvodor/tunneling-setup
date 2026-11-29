// Package config reads the stand parameters from .env.
//
// The file is read with CR stripped from every line (Windows editors write CRLF
// and a stray \r inside MT_PASS breaks the REST login), KEY=VALUE pairs are taken
// verbatim, unknown keys are ignored, and every parameter except MT_USER/MT_PASS
// has a built-in default that also applies when the value is empty. Values can
// also come from the environment; the file overrides them.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	// DefaultFileName is looked up next to the binary when ENV_FILE is not set.
	DefaultFileName = ".env"

	// Built-in stand defaults.
	DefaultHost         = "192.168.88.1"
	DefaultLANSubnet    = "192.168.88.0/24"
	DefaultTunnelGW     = "192.168.88.186"
	DefaultTable        = "vpn"
	DefaultDstList      = "vpn-dst"
	DefaultStageList    = "vpn-stage"
	DefaultSchedTime    = "04:30:00"
	DefaultSyncInterval = "5m"
)

// knownKeys are the parameters the script understands; the same names are read
// from the environment (bash sources .env on top of the shell environment).
var knownKeys = []string{
	"MT_HOST", "MT_USER", "MT_PASS",
	"LAN_SUBNET", "TUNNEL_GW", "TABLE", "DST_LIST", "STAGE_LIST",
	"SCHED_TIME", "SYNC_INTERVAL",
}

// Tag marks every object the script creates (rules, scripts, schedulers). It is
// not configurable via .env - the bash script hard-codes it as well.
const Tag = "vpn-tunnel:"

// RouterOS script names. Like Tag they are fixed: .env carries parameters only.
const (
	SetupScript   = "vpn-setup"
	UpdateScript  = "vpn-ips-update"
	ApplyScript   = "vpn-ips-apply"
	DstScript     = "vpn-dst-build"
	SyncScript    = "vpn-host-sync"
	CleanupScript = "vpn-cleanup"
)

// Config is the stand configuration read from .env.
type Config struct {
	Path  string // env file that was read (or attempted)
	Found bool   // file existed and was read

	Host string // MT_HOST - RouterOS REST API host
	User string // MT_USER - required, no default
	Pass string // MT_PASS - required, no default

	LANSubnet    string // LAN_SUBNET - clients whose traffic goes to the tunnel
	TunnelGW     string // TUNNEL_GW - RaspberryPi, the tunnel gateway
	Table        string // TABLE - routing table for tunnel traffic
	DstList      string // DST_LIST - union address list read by mangle/raw
	StageList    string // STAGE_LIST - staging address list of the updater
	SchedTime    string // SCHED_TIME - daily IP list refresh time
	SyncInterval string // SYNC_INTERVAL - wildcard top-up interval
}

// Default returns the configuration in effect when .env is absent.
func Default(path string) Config {
	return Config{
		Path:         path,
		Host:         DefaultHost,
		LANSubnet:    DefaultLANSubnet,
		TunnelGW:     DefaultTunnelGW,
		Table:        DefaultTable,
		DstList:      DefaultDstList,
		StageList:    DefaultStageList,
		SchedTime:    DefaultSchedTime,
		SyncInterval: DefaultSyncInterval,
	}
}

// ResolvePath returns the env file to read: ENV_FILE if set, otherwise ".env"
// next to the executable (bash looks for it next to the script).
func ResolvePath() (string, error) {
	if p := strings.TrimSpace(os.Getenv("ENV_FILE")); p != "" {
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot determine the executable path: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), DefaultFileName), nil
}

// Load reads the parameters: the environment first (like the shell that sources
// .env), then the file on top of it. A missing file is not an error: the defaults
// (and any environment values) apply and Found stays false (bash: ENV_FOUND=no).
// Only unreadable/corrupt files fail.
func Load(path string) (Config, error) {
	cfg := Default(path)
	values := fromEnvironment()

	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		cfg.Found = true
		for k, v := range parse(strings.ReplaceAll(string(raw), "\r", "")) {
			values[k] = v
		}
	case errors.Is(err, fs.ErrNotExist):
		// no file: defaults + environment only
	default:
		return cfg, err
	}

	set := func(key string, dst *string) {
		if v := values[key]; v != "" {
			*dst = v
		}
	}
	set("MT_HOST", &cfg.Host)
	set("LAN_SUBNET", &cfg.LANSubnet)
	set("TUNNEL_GW", &cfg.TunnelGW)
	set("TABLE", &cfg.Table)
	set("DST_LIST", &cfg.DstList)
	set("STAGE_LIST", &cfg.StageList)
	set("SCHED_TIME", &cfg.SchedTime)
	set("SYNC_INTERVAL", &cfg.SyncInterval)
	// no defaults for the credentials - they live in .env (or the environment)
	cfg.User = values["MT_USER"]
	cfg.Pass = values["MT_PASS"]

	return cfg, nil
}

// fromEnvironment collects the known keys that are present in the environment.
func fromEnvironment() map[string]string {
	values := make(map[string]string, len(knownKeys))
	for _, key := range knownKeys {
		if v, ok := os.LookupEnv(key); ok {
			values[key] = v
		}
	}
	return values
}

// parse splits KEY=VALUE lines. Blank lines and whole-line comments are skipped,
// an optional "export " prefix is accepted, surrounding quotes are stripped.
func parse(raw string) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		s = strings.TrimSpace(strings.TrimPrefix(s, "export "))
		eq := strings.Index(s, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(s[:eq])
		val := strings.TrimSpace(s[eq+1:])
		if n := len(val); n >= 2 {
			if (val[0] == '"' && val[n-1] == '"') || (val[0] == '\'' && val[n-1] == '\'') {
				val = val[1 : n-1]
			}
		}
		values[key] = val
	}
	return values
}

// CredentialsError reports a missing RouterOS login.
type CredentialsError struct {
	Path string
}

func (e *CredentialsError) Error() string {
	return fmt.Sprintf("RouterOS credentials are not set: fill MT_USER/MT_PASS in %s (template: .env.example)", e.Path)
}

// RequireCredentials mirrors require_credentials in bash: both MT_USER and
// MT_PASS must be non-empty, otherwise the caller exits with code 2.
func (c Config) RequireCredentials() error {
	if c.User != "" && c.Pass != "" {
		return nil
	}
	return &CredentialsError{Path: c.Path}
}

// REST returns the RouterOS REST API base URL (bash: REST="http://$MIKROTIK/rest").
func (c Config) REST() string {
	return "http://" + c.Host + "/rest"
}
