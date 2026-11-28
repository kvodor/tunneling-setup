package modes

import (
	"io"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/routing"
)

// Verify prints the configured state and changes nothing (bash: main_verify).
// Only GET requests are sent: this mode is safe to run on the live stand.
func Verify(w io.Writer, cfg config.Config, routes *routing.Config) error {
	p := report.Printer{W: w}
	p.Hdr("Environment")
	p.ShowEnv(cfg)

	src := newClient(cfg)
	if err := p.Objects(src, cfg); err != nil {
		return err
	}
	if err := p.Lists(src, reportLists(cfg, routes)); err != nil {
		return err
	}
	return p.LogTail(src, "vpn-")
}
