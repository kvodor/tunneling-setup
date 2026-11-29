package modes

import (
	"fmt"
	"io"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/routing"
)

// Cleanup removes everything --setup creates: the tagged firewall rules, the
// managed address lists, the routing table with its default route, both
// schedulers, the leftover files and the RouterOS scripts themselves
// (bash: main_cleanup).
//
// The removal itself runs in the vpn-cleanup script on the router, which is
// pushed and started first. The scripts are deleted one by one afterwards - a
// script cannot remove itself while it is still running.
func Cleanup(w io.Writer, cfg config.Config, routes *routing.Config) error {
	p := report.Printer{W: w}
	client := newClient(cfg)

	p.Hdr("Cleanup")

	if err := upload(p, client, config.CleanupScript, cfg, routes); err != nil {
		return err
	}
	// bash runs the script without checking the result and goes on with the
	// deletion; the failure line has already been printed by start()
	_ = start(p, client, config.CleanupScript)

	fmt.Fprintln(w, "   router objects removed")

	for _, name := range []string{
		config.UpdateScript, config.ApplyScript, config.DstScript, config.SyncScript,
		config.SetupScript, config.CleanupScript,
	} {
		id, err := client.ScriptID(name)
		if err != nil {
			return err
		}
		if id == "" {
			continue // bash: [ -n "$id" ] && ...
		}
		if err := client.Delete("/system/script/" + id); err != nil {
			return err
		}
		fmt.Fprintf(w, "   RouterOS script '%s' deleted\n", name)
	}

	return p.Objects(client, cfg)
}
