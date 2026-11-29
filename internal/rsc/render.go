// Package rsc carries the RouterOS scripts that the binary pushes to the router.
//
// The texts are embedded verbatim from internal/rsc/*.rsc. They hold no routed
// resources: the address lists, sources, hostnames and wildcard zones are
// placeholders ({{LISTS}}, {{SRCS}}, {{HOSTS}}, {{WILD}}, {{APPLY_LISTS}},
// {{CLEANUP_LISTS}}) that are filled from routing.yml on every push.
// {{APPLY_LISTS}} is the list of service address lists and is used by both
// stages of the refresh: vpn-ips-update marks the lists whose staging finished,
// vpn-ips-apply rebuilds them. The .env
// parameters (LAN/GW/TBL/DST/STAGE, scheduler times) are substituted in the same
// pass. Everything else - including the comments that document RouterOS quirks -
// stays as it is: those workarounds are what makes the scripts work on the
// router.
package rsc

import (
	"embed"
	"fmt"
	"regexp"
	"strings"

	"miktunnel/internal/config"
	"miktunnel/internal/routing"
)

// Names lists the embedded scripts in the order they are pushed by --setup.
var Names = []string{"vpn-setup", "vpn-ips-update", "vpn-ips-apply", "vpn-dst-build", "vpn-host-sync"}

//go:embed vpn-setup.rsc vpn-ips-update.rsc vpn-ips-apply.rsc vpn-dst-build.rsc vpn-host-sync.rsc vpn-cleanup.rsc
var files embed.FS

// The patterns mirror the sed -e expressions of sync_params in the bash script;
// rePlaceholder finds a template marker that the substitution below missed.
var (
	reLocalLAN    = regexp.MustCompile(`^(:local LAN[[:space:]]*)".*"`)
	reLocalGW     = regexp.MustCompile(`^(:local GW[[:space:]]*)".*"`)
	reLocalTBL    = regexp.MustCompile(`^(:local TBL[[:space:]]*)".*"`)
	reLocalDST    = regexp.MustCompile(`^(:local DST[[:space:]]*)".*"`)
	reLocalSTAGE  = regexp.MustCompile(`^(:local STAGE[[:space:]]*)".*"`)
	reStartTime   = regexp.MustCompile(`start-time=[0-9][0-9:]*`)
	rePlaceholder = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)
)

// Render returns the given script with the routed resources from routing.yml and
// the stand parameters of cfg substituted, and CR stripped (bash: sync_params,
// then "tr -d '\r'" before printing or pushing). The result keeps the trailing
// newline of the source text.
//
// routes must not be nil: a script pushed without resources would silently clear
// the router state, so a missing configuration is an error.
func Render(name string, cfg config.Config, routes *routing.Config) (string, error) {
	raw, err := files.ReadFile(name + ".rsc")
	if err != nil {
		return "", fmt.Errorf("unknown RouterOS script %q: %w", name, err)
	}
	if routes == nil {
		return "", fmt.Errorf("%s: routing configuration is required", name)
	}
	text := render(string(raw), cfg, routes)
	if left := rePlaceholder.FindString(text); left != "" {
		return "", fmt.Errorf("%s: template placeholder %s was not substituted", name, left)
	}
	return text, nil
}

// render applies the parameter substitutions to the template first and fills the
// resource placeholders afterwards: the arrays come from routing.yml verbatim and
// must not be rewritten by the .env replacement pass.
func render(text string, cfg config.Config, routes *routing.Config) string {
	text = strings.ReplaceAll(text, "\r", "")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = renderLine(line, cfg)
	}
	text = strings.Join(lines, "\n")
	if routes != nil {
		text = strings.ReplaceAll(text, "{{LISTS}}", listLiteral(managedLists(cfg, routes)))
		text = strings.ReplaceAll(text, "{{SRCS}}", listLiteral(routes.Sources()))
		text = strings.ReplaceAll(text, "{{HOSTS}}", listLiteral(routes.Hosts()))
		text = strings.ReplaceAll(text, "{{WILD}}", listLiteral(routes.Wildcards()))
		text = strings.ReplaceAll(text, "{{APPLY_LISTS}}", listLiteral(routes.ServiceLists()))
		text = strings.ReplaceAll(text, "{{CLEANUP_LISTS}}", listLiteral(cleanupLists(cfg, routes)))
	}
	return text
}

// managedLists returns every list vpn-setup clears: the service lists from
// routing.yml plus the union and staging lists of the stand (.env).
func managedLists(cfg config.Config, routes *routing.Config) []string {
	return append(routes.ServiceLists(), cfg.DstList, cfg.StageList)
}

// cleanupLists is managedLists plus the legacy names of the earlier attempts.
func cleanupLists(cfg config.Config, routes *routing.Config) []string {
	return append(managedLists(cfg, routes), routing.LegacyLists...)
}

// listLiteral renders a RouterOS array literal: {"a";"b";"c"}. The values are
// validated by routing.Config.Validate (no quotes or backslashes in sources,
// hostnames, wildcards and list names); escaping here is only a safety net.
func listLiteral(items []string) string {
	quoted := make([]string, len(items))
	for i, item := range items {
		quoted[i] = quote(item)
	}
	return "{" + strings.Join(quoted, ";") + "}"
}

// quote renders a RouterOS string literal.
func quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

// renderLine applies the eleven sync_params substitutions in the order of the
// sed chain: the specific ":local X" rules first, then the global replacements.
// The order matters - the ":local DST" line is rewritten before the generic
// "vpn-dst" sweep, otherwise the value would be substituted twice.
func renderLine(line string, cfg config.Config) string {
	line = replaceQuoted(line, reLocalLAN, cfg.LANSubnet)
	line = replaceQuoted(line, reLocalGW, cfg.TunnelGW)
	line = replaceQuoted(line, reLocalTBL, cfg.Table)
	line = replaceQuoted(line, reLocalDST, cfg.DstList)
	line = replaceQuoted(line, reLocalSTAGE, cfg.StageList)
	line = strings.ReplaceAll(line, "vpn-dst", cfg.DstList)
	line = strings.ReplaceAll(line, "vpn-stage", cfg.StageList)
	line = strings.ReplaceAll(line, `routing-table="vpn"`, `routing-table="`+cfg.Table+`"`)
	line = strings.ReplaceAll(line, `name="vpn"`, `name="`+cfg.Table+`"`)
	line = replaceFirst(line, reStartTime, "start-time="+cfg.SchedTime)
	line = strings.ReplaceAll(line, "interval=5m", "interval="+cfg.SyncInterval)
	return line
}

// replaceQuoted rewrites `prefix"..."` keeping the captured prefix (sed: \1"value").
// The value is written literally, so "$" and "&" inside it are not interpreted.
func replaceQuoted(line string, re *regexp.Regexp, value string) string {
	m := re.FindStringSubmatch(line)
	if m == nil {
		return line
	}
	return m[1] + `"` + value + `"`
}

// replaceFirst replaces the first match only (sed expression without the g flag).
func replaceFirst(line string, re *regexp.Regexp, repl string) string {
	loc := re.FindStringIndex(line)
	if loc == nil {
		return line
	}
	return line[:loc[0]] + repl + line[loc[1]:]
}
