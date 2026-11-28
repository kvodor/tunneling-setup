// Package routing loads the routing configuration (routing.yml): which services go
// through the tunnel, where their IP lists come from, which hostnames to resolve on
// the router, which wildcard zones to watch and which acceptance checks to run.
//
// The file holds data only - no routing logic. The RouterOS scripts stay in
// internal/rsc; this package supplies the arrays they need (lists, sources, hosts,
// wildcards) and the checks for --test.
package routing

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Version is the only configuration schema this build understands.
const Version = 1

// DefaultFileName is looked up next to the binary when neither --config nor
// CONFIG_FILE is given.
const DefaultFileName = "routing.yml"

// LegacyLists are list names from the earlier attempts. They are not part of the
// configuration any more, but --cleanup removes them so that an old stand gets
// cleaned up completely.
var LegacyLists = []string{"toVPN", "toVPN-Telegram", "vpn-test-list", "p2-stage", "p3-list", "p3rest"}

// Config is the whole routing.yml.
type Config struct {
	Version  int       `yaml:"version"`
	Router   Router    `yaml:"router"`
	Schedule Schedule  `yaml:"schedule"`
	Services []Service `yaml:"services"`
	Tests    []Test    `yaml:"tests"`

	path string // file the configuration was read from
}

// Router holds the stand parameters that used to live in .env.
type Router struct {
	Host      string `yaml:"host"`
	Table     string `yaml:"table"`
	DstList   string `yaml:"dst_list"`
	StageList string `yaml:"stage_list"`
	LANSubnet string `yaml:"lan_subnet"`
	TunnelGW  string `yaml:"tunnel_gw"`
}

// Schedule holds the two RouterOS scheduler intervals.
type Schedule struct {
	Refresh      string `yaml:"refresh"`
	WildcardSync string `yaml:"wildcard_sync"`
}

// Service is one address list on the router and the way it is filled.
type Service struct {
	Name      string   `yaml:"name"`
	List      string   `yaml:"list"`
	Sources   []string `yaml:"sources"`
	Hosts     []string `yaml:"hosts"`
	Wildcards []string `yaml:"wildcards"`
}

// Test is one acceptance check (--test).
type Test struct {
	Name    string   `yaml:"name"`
	URL     string   `yaml:"url"`
	Marker  string   `yaml:"marker"`
	MinSize int      `yaml:"min_size"`
	Codes   []string `yaml:"codes"`
}

// Path returns the file the configuration was read from.
func (c *Config) Path() string { return c.path }

// DefaultPath returns the file to read when no path was given explicitly:
// CONFIG_FILE, otherwise routing.yml next to the binary.
func DefaultPath() (string, error) {
	if p := strings.TrimSpace(os.Getenv("CONFIG_FILE")); p != "" {
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot determine the executable path: %w", err)
	}
	return filepath.Join(filepath.Dir(exe), DefaultFileName), nil
}

// ResolvePath returns the configuration file to read: an explicitly given path
// (--config), otherwise CONFIG_FILE, otherwise routing.yml next to the binary.
func ResolvePath(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return explicit, nil
	}
	return DefaultPath()
}

// Load reads and validates the YAML file. Unknown fields are an error: a typo in
// the configuration must not be ignored silently.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s not found - copy routing.example.yml to %s", path, path)
		}
		return nil, err
	}

	cfg := &Config{}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: file is empty", path)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg.path = path

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

var (
	nameRe     = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	hostRe     = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
	zoneRe     = regexp.MustCompile(`^\*\.[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])$`)
	timeRe     = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]$`)
	intervalRe = regexp.MustCompile(`^[1-9][0-9]*[smhd]$`)
	codeRe     = regexp.MustCompile(`^[1-5][0-9][0-9]$`)
)

// Validate checks the whole file. The error names the field
// (services[2].hosts[0]: ...), so a typo is easy to find.
func (c *Config) Validate() error {
	if c.Version != Version {
		return fmt.Errorf("version: %d, want %d (this build understands only version %d)", c.Version, Version, Version)
	}
	if err := c.Router.validate(); err != nil {
		return err
	}
	if err := c.Schedule.validate(); err != nil {
		return err
	}
	if len(c.Services) == 0 {
		return errors.New("services: at least one service is required")
	}
	if len(c.Tests) == 0 {
		return errors.New("tests: at least one acceptance check is required")
	}

	used := make(map[string]string, len(c.Services))
	for i, s := range c.Services {
		if err := s.validate(c); err != nil {
			return fmt.Errorf("services[%d] (%s): %w", i, s.Name, err)
		}
		if prev, ok := used[s.List]; ok {
			return fmt.Errorf("services[%d].list: %q is already used by service %q", i, s.List, prev)
		}
		used[s.List] = s.Name
	}

	names := make(map[string]bool, len(c.Tests))
	for i, t := range c.Tests {
		if err := t.validate(); err != nil {
			return fmt.Errorf("tests[%d] (%s): %w", i, t.Name, err)
		}
		if names[t.Name] {
			return fmt.Errorf("tests[%d].name: %q is used twice", i, t.Name)
		}
		names[t.Name] = true
	}
	return nil
}

func (r Router) validate() error {
	if r.Host == "" {
		return errors.New("router.host: empty")
	}
	if strings.Contains(r.Host, "://") || strings.ContainsAny(r.Host, "/ \t") {
		return fmt.Errorf("router.host: %q must be a host or host:port without a scheme", r.Host)
	}
	for _, f := range []struct{ name, value string }{
		{"table", r.Table},
		{"dst_list", r.DstList},
		{"stage_list", r.StageList},
	} {
		if !nameRe.MatchString(f.value) {
			return fmt.Errorf("router.%s: %q must match %s", f.name, f.value, nameRe)
		}
	}
	if r.Table == r.DstList || r.Table == r.StageList || r.DstList == r.StageList {
		return errors.New("router: table, dst_list and stage_list must be different")
	}
	if _, err := netip.ParsePrefix(r.LANSubnet); err != nil {
		return fmt.Errorf("router.lan_subnet: %q is not a CIDR prefix", r.LANSubnet)
	}
	if _, err := netip.ParseAddr(r.TunnelGW); err != nil {
		return fmt.Errorf("router.tunnel_gw: %q is not an IP address", r.TunnelGW)
	}
	return nil
}

func (s Schedule) validate() error {
	if !timeRe.MatchString(s.Refresh) {
		return fmt.Errorf("schedule.refresh: %q is not a HH:MM:SS time", s.Refresh)
	}
	if !intervalRe.MatchString(s.WildcardSync) {
		return fmt.Errorf("schedule.wildcard_sync: %q is not an interval like 5m", s.WildcardSync)
	}
	return nil
}

func (s Service) validate(cfg *Config) error {
	if s.Name == "" {
		return errors.New("name: empty")
	}
	if !nameRe.MatchString(s.List) {
		return fmt.Errorf("list: %q must match %s", s.List, nameRe)
	}
	switch s.List {
	case cfg.Router.DstList, cfg.Router.StageList:
		return fmt.Errorf("list: %q is reserved for the union/staging list", s.List)
	}
	for _, legacy := range LegacyLists {
		if s.List == legacy {
			return fmt.Errorf("list: %q is a legacy name - pick another one", s.List)
		}
	}
	if len(s.Sources)+len(s.Hosts)+len(s.Wildcards) == 0 {
		return errors.New("sources/hosts/wildcards: the service has nothing to put into its list")
	}
	for i, src := range s.Sources {
		if err := validateSource(src); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
	}
	for i, host := range s.Hosts {
		if strings.HasPrefix(host, "*") {
			return fmt.Errorf("hosts[%d]: %q is a wildcard - move it to wildcards", i, host)
		}
		if !hostRe.MatchString(host) || !strings.Contains(host, ".") {
			return fmt.Errorf("hosts[%d]: %q is not a valid hostname", i, host)
		}
	}
	for i, zone := range s.Wildcards {
		if !zoneRe.MatchString(zone) {
			return fmt.Errorf("wildcards[%d]: %q must look like *.example.com", i, zone)
		}
	}
	return nil
}

func validateSource(raw string) error {
	if strings.ContainsAny(raw, " \"'\\") {
		return fmt.Errorf("%q: quotes, spaces and backslashes are not allowed", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q: %v", raw, err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("%q: only https:// sources are allowed", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%q: no host", raw)
	}
	return nil
}

func (t Test) validate() error {
	if t.Name == "" {
		return errors.New("name: empty")
	}
	u, err := url.Parse(t.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("url: %q must be an https URL", t.URL)
	}
	if t.MinSize <= 0 {
		return fmt.Errorf("min_size: %d must be positive", t.MinSize)
	}
	for i, code := range t.Codes {
		if !codeRe.MatchString(code) {
			return fmt.Errorf("codes[%d]: %q is not an HTTP status code", i, code)
		}
	}
	return nil
}

// ServiceLists returns the per-service address lists in configuration order.
func (c *Config) ServiceLists() []string {
	lists := make([]string, 0, len(c.Services))
	for _, s := range c.Services {
		lists = append(lists, s.List)
	}
	return lists
}

// Lists returns the managed address lists: the service lists in configuration
// order, then the union list and the staging list.
func (c *Config) Lists() []string {
	return append(c.ServiceLists(), c.Router.DstList, c.Router.StageList)
}

// CleanupLists returns everything --cleanup removes: the managed lists and the
// legacy names from the earlier attempts.
func (c *Config) CleanupLists() []string {
	return append(c.Lists(), LegacyLists...)
}

// Sources returns "<list>|<url>" entries in configuration order.
func (c *Config) Sources() []string {
	var out []string
	for _, s := range c.Services {
		for _, src := range s.Sources {
			out = append(out, s.List+"|"+src)
		}
	}
	return out
}

// Hosts returns "<list>|<host>" for every hostname and wildcard. Wildcards keep
// their leading "*." - the RouterOS script skips them in the resolve loop and
// fills them from the DNS cache.
func (c *Config) Hosts() []string {
	var out []string
	for _, s := range c.Services {
		for _, host := range s.Hosts {
			out = append(out, s.List+"|"+host)
		}
		for _, zone := range s.Wildcards {
			out = append(out, s.List+"|"+zone)
		}
	}
	return out
}

// Wildcards returns "<list>|*.<zone>" pairs for vpn-host-sync.
func (c *Config) Wildcards() []string {
	var out []string
	for _, s := range c.Services {
		for _, zone := range s.Wildcards {
			out = append(out, s.List+"|"+zone)
		}
	}
	return out
}

// AcceptedCodes returns the HTTP codes a check accepts; 200 by default.
func (t Test) AcceptedCodes() []string {
	if len(t.Codes) == 0 {
		return []string{"200"}
	}
	return t.Codes
}
