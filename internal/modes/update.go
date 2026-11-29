package modes

import (
	"errors"
	"fmt"
	"io"
	"time"

	"miktunnel/internal/config"
	"miktunnel/internal/report"
	"miktunnel/internal/ros"
	"miktunnel/internal/routing"
	"miktunnel/internal/rsc"
)

// ErrFailed means the mode has already printed the reason; the caller should exit
// with code 1 without adding another message (this keeps the output identical to
// the bash version, which prints the reason inside the mode).
var ErrFailed = errors.New("mode failed")

// Update refreshes the IP lists on the router (bash: main_update).
//
// The refresh runs in stages on purpose: the router kills a script started through
// the REST API after 60 seconds ('Session closed'), so "collect into the staging
// list", "swap the staging list into the service lists", "rebuild the union list"
// and "top up the wildcard names" are four separate REST calls. Each script is
// re-uploaded right before it is started, exactly like bash does.
func Update(w io.Writer, cfg config.Config, routes *routing.Config) error {
	p := report.Printer{W: w}
	client := newClient(cfg)

	p.Hdr("Refresh IP lists (%s)", config.UpdateScript)

	t0 := time.Now()
	if err := upload(p, client, config.UpdateScript, cfg, routes); err != nil {
		return err
	}
	if err := start(p, client, config.UpdateScript); err != nil {
		p.Err("IP lists NOT staged - see the error above")
		p.Warn("if this followed --setup the lists are empty now - run --update again")
		return ErrFailed
	}
	fmt.Fprintf(w, "   stage 1/3 %s finished in %ds\n", config.UpdateScript, elapsed(t0))

	t1 := time.Now()
	if err := upload(p, client, config.ApplyScript, cfg, routes); err != nil {
		return err
	}
	if err := start(p, client, config.ApplyScript); err != nil {
		p.Err("staged IP lists NOT applied - see the error above")
		return ErrFailed
	}
	fmt.Fprintf(w, "   stage 2/3 %s finished in %ds\n", config.ApplyScript, elapsed(t1))

	t2 := time.Now()
	if err := upload(p, client, config.DstScript, cfg, routes); err != nil {
		return err
	}
	if err := start(p, client, config.DstScript); err != nil {
		p.Err("union list %s NOT rebuilt - see the error above", cfg.DstList)
		return ErrFailed
	}
	fmt.Fprintf(w, "   stage 3/3 %s finished in %ds\n", config.DstScript, elapsed(t2))

	// The wildcard top-up is best effort: the lists themselves are up to date at
	// this point, so a failure only produces a warning - and the exit code stays 0,
	// exactly like in bash.
	t3 := time.Now()
	if err := upload(p, client, config.SyncScript, cfg, routes); err != nil {
		return err
	}
	if err := start(p, client, config.SyncScript); err != nil {
		p.Warn("wildcard hostnames NOT synced (the IP lists themselves are up to date)")
	} else {
		fmt.Fprintf(w, "   %s finished in %ds\n", config.SyncScript, elapsed(t3))
	}

	if err := p.Lists(client, reportLists(cfg, routes)); err != nil {
		return err
	}
	return p.LogTail(client, "vpn-")
}

// upload renders the embedded script with the values in effect and pushes it to
// the router, printing the bash line for the result.
func upload(p report.Printer, client *ros.Client, name string, cfg config.Config, routes *routing.Config) error {
	text, err := rsc.Render(name, cfg, routes)
	if err != nil {
		return err
	}
	created, err := client.PushScript(name, text)
	if err != nil {
		return err
	}
	if created {
		fmt.Fprintf(p.W, "  RouterOS script '%s' created\n", name)
	} else {
		fmt.Fprintf(p.W, "  RouterOS script '%s' updated\n", name)
	}
	return nil
}

// start runs a script and prints what bash prints: the retry warning, and the
// failure with the body of the answer.
func start(p report.Printer, client *ros.Client, name string) error {
	retried, err := client.RunScript(name)
	if retried {
		p.Warn("RouterOS script '%s': first start failed, retry succeeded", name)
	}
	if err != nil {
		p.Err("%s", err)
		return err
	}
	return nil
}

// elapsed returns whole seconds like bash's $SECONDS arithmetic.
func elapsed(since time.Time) int {
	return int(time.Since(since).Seconds())
}

// reportLists returns the list names --verify and --update print: the union
// list, the service lists from routing.yml, the staging list and the legacy
// names of the earlier attempts.
func reportLists(cfg config.Config, routes *routing.Config) []string {
	names := []string{cfg.DstList}
	names = append(names, routes.ServiceLists()...)
	names = append(names, cfg.StageList)
	return append(names, routing.LegacyLists...)
}
