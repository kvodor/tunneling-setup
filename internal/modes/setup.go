package modes

import (
	"fmt"
	"io"
	"os/exec"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/ros"
)

// pingGateway reports whether the tunnel gateway answers. The second result is
// false when the host has no ping at all (bash: command -v ping) and the check is
// skipped. It is a variable so the tests do not have to touch the real gateway.
var pingGateway = func(gateway string) (reachable, available bool) {
	path, err := exec.LookPath("ping")
	if err != nil {
		return false, false
	}
	return exec.Command(path, "-c1", "-W2", gateway).Run() == nil, true
}

// Setup configures the router from scratch (bash: main_setup): preflight, upload
// the four scripts, apply vpn-setup, then refresh the IP lists.
//
// This is the destructive mode: vpn-setup clears the managed address lists and
// recreates every object it owns. Take a backup (/export) before running it on a
// live stand.
func Setup(w io.Writer, cfg config.Config) error {
	p := report.Printer{W: w}
	client := newClient(cfg)

	if err := preflight(p, client, cfg); err != nil {
		return err
	}

	p.Hdr("Push RouterOS scripts")
	for _, name := range []string{
		config.UpdateScript, config.ApplyScript, config.SyncScript, config.SetupScript,
	} {
		if err := upload(p, client, name, cfg); err != nil {
			return err
		}
	}

	p.Hdr("Apply configuration (%s)", config.SetupScript)
	if err := start(p, client, config.SetupScript); err != nil {
		p.Err("configuration NOT applied - see the error above")
		return ErrFailed
	}
	fmt.Fprintf(w, "   %s finished\n", config.SetupScript)

	return Update(w, cfg)
}

// preflight prints the environment, checks the REST API and pings the tunnel
// gateway (bash: preflight). A dead REST API stops the setup, a silent gateway
// only produces a warning.
func preflight(p report.Printer, client *ros.Client, cfg config.Config) error {
	p.Hdr("Preflight")
	p.ShowEnv(cfg)

	res, err := client.SystemResource()
	if err != nil {
		p.Err("cannot talk to the RouterOS REST API at %s - check MT_HOST/MT_USER/MT_PASS in %s",
			cfg.REST(), cfg.Path)
		return ErrFailed
	}
	fmt.Fprintf(p.W, "   router: %s | RouterOS %s | uptime %s\n", res.BoardName, res.Version, res.Uptime)

	if reachable, available := pingGateway(cfg.TunnelGW); available {
		if reachable {
			fmt.Fprintf(p.W, "   tunnel gateway %s reachable\n", cfg.TunnelGW)
		} else {
			p.Warn("tunnel gateway %s does not answer ping (continuing)", cfg.TunnelGW)
		}
	}
	return nil
}

// Objects prints the state of the router (bash: show_objects, called from the
// --setup branch of the case statement right after main_setup).
func Objects(w io.Writer, cfg config.Config) error {
	return report.Printer{W: w}.Objects(newClient(cfg), cfg)
}
