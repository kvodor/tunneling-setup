// Package rsc carries the RouterOS scripts that the binary pushes to the router.
//
// The texts are embedded verbatim from internal/rsc/*.rsc and differ from the
// originals only by the parameter substitution applied on every push: LAN/GW/TBL/
// DST/STAGE, the list names, the routing table in routing-table="..." /
// name="...", start-time and interval. Everything else - including the comments
// that document RouterOS quirks - stays as it is: those workarounds are what makes
// the scripts work on the router.
package rsc

import (
	"embed"
	"fmt"
	"regexp"
	"strings"

	"miktunnel/internal/config"
)

// Names lists the embedded scripts in the order they are pushed by --setup.
var Names = []string{"vpn-setup", "vpn-ips-update", "vpn-ips-apply", "vpn-host-sync"}

//go:embed vpn-setup.rsc vpn-ips-update.rsc vpn-ips-apply.rsc vpn-host-sync.rsc vpn-cleanup.rsc
var files embed.FS

// The patterns mirror the sed -e expressions of sync_params in the bash script.
var (
	reLocalLAN   = regexp.MustCompile(`^(:local LAN[[:space:]]*)".*"`)
	reLocalGW    = regexp.MustCompile(`^(:local GW[[:space:]]*)".*"`)
	reLocalTBL   = regexp.MustCompile(`^(:local TBL[[:space:]]*)".*"`)
	reLocalDST   = regexp.MustCompile(`^(:local DST[[:space:]]*)".*"`)
	reLocalSTAGE = regexp.MustCompile(`^(:local STAGE[[:space:]]*)".*"`)
	reStartTime  = regexp.MustCompile(`start-time=[0-9][0-9:]*`)
)

// Render returns the given script with the parameters of cfg substituted and CR
// stripped (bash: sync_params, then "tr -d '\r'" before printing or pushing).
// The result keeps the trailing newline of the source text.
func Render(name string, cfg config.Config) (string, error) {
	raw, err := files.ReadFile(name + ".rsc")
	if err != nil {
		return "", fmt.Errorf("unknown RouterOS script %q: %w", name, err)
	}
	return render(string(raw), cfg), nil
}

// render applies the substitutions to a whole text, line by line - exactly how
// sed processes one -e expression after another on every line.
func render(text string, cfg config.Config) string {
	text = strings.ReplaceAll(text, "\r", "")
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = renderLine(line, cfg)
	}
	return strings.Join(lines, "\n")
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
