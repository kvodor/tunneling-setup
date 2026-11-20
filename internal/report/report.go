// Package report renders the human-readable output of the tool: the coloured
// helpers, the environment block and the state report. The escape sequences and
// the spacing are stable, so the output can be diffed between runs and machines.
package report

import (
	"fmt"
	"io"

	"miktunnel/internal/config"
)

// ANSI sequences, same as the bash helpers.
const (
	green  = "\033[32m"
	yellow = "\033[33m"
	red    = "\033[31m"
	bold   = "\033[1m"
	reset  = "\033[0m"
)

// Printer writes the report. Everything goes to W (stdout): the bash helpers use
// printf, i.e. stdout as well, and the golden files were captured that way.
type Printer struct {
	W io.Writer
}

// OK is c_ok: a green line.
func (p Printer) OK(format string, a ...any) { p.colored(green, format, a...) }

// Warn is c_warn: a yellow line.
func (p Printer) Warn(format string, a ...any) { p.colored(yellow, format, a...) }

// Err is c_err: a red line (still written to stdout, exactly like bash).
func (p Printer) Err(format string, a ...any) { p.colored(red, format, a...) }

// Hdr is hdr: a bold section title preceded by an empty line.
func (p Printer) Hdr(format string, a ...any) {
	fmt.Fprintf(p.W, "\n"+bold+"== %s =="+reset+"\n", fmt.Sprintf(format, a...))
}

func (p Printer) colored(color, format string, a ...any) {
	fmt.Fprintf(p.W, color+"%s"+reset+"\n", fmt.Sprintf(format, a...))
}

// ShowEnv prints which env file and which parameters are in effect (bash
// show_env). It never prints MT_PASS - the output says "password ***".
func (p Printer) ShowEnv(cfg config.Config) {
	if cfg.Found {
		fmt.Fprintf(p.W, "   env file: %s\n", cfg.Path)
	} else {
		p.Warn("   env file: %s not found - using built-in defaults (see .env.example)", cfg.Path)
	}
	fmt.Fprintf(p.W, "   settings: %s (user %s, password ***) | LAN %s | tunnel gw %s\n",
		cfg.REST(), cfg.User, cfg.LANSubnet, cfg.TunnelGW)
	fmt.Fprintf(p.W, "             table %s | list %s | staging %s | refresh %s\n",
		cfg.Table, cfg.DstList, cfg.StageList, cfg.SchedTime)
}
