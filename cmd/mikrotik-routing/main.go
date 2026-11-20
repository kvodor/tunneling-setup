// Command mikrotik-routing configures MikroTik routing through the RaspberryPi ->
// VPS OpenConnect tunnel: it pushes the RouterOS scripts, runs them over the REST
// API and verifies the result. --dry-run prints the requests a mode would send
// instead of applying them.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"miktunnel/internal/config"
	"miktunnel/internal/modes"
	"miktunnel/internal/report"
)

// Exit codes, same as the bash script.
const (
	exitOK     = 0
	exitFailed = 1 // configuration/update failed
	exitUsage  = 2 // credentials missing or unknown option
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the dispatcher (the "case" of the bash script) and returns the exit code.
// Branches are handled in the same order as in bash: help first, then the
// unknown-option branch, then .env, then the credentials check.
func run(args []string, stdout, stderr io.Writer) int {
	dryRun, rest := splitDryRun(args)

	arg := "--setup" // bash: case "${1:---setup}"
	if len(rest) > 0 {
		arg = rest[0]
	}

	if arg == "-h" || arg == "--help" || arg == "help" {
		usage(stdout)
		return exitOK
	}

	p := report.Printer{W: stdout}

	switch arg {
	case "--setup", "--all", "--update", "--update-only", "--verify", "--test", "--cleanup", "--print-rsc":
		// known modes - handled below
	default:
		p.Err("unknown option: %s", arg)
		usage(stdout)
		return exitUsage
	}

	path, err := config.ResolvePath()
	if err != nil {
		fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
		return exitFailed
	}
	cfg, err := config.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "mikrotik-routing: cannot read %s: %v\n", path, err)
		return exitFailed
	}

	// bash: require_credentials before every mode that talks to the router;
	// --print-rsc needs no credentials (it only renders the embedded texts)
	if arg != "--print-rsc" {
		if err := cfg.RequireCredentials(); err != nil {
			p.Err("%s", err)
			return exitUsage
		}
	}

	out := io.Writer(stdout)
	if dryRun {
		// the plan goes to stdout (one request per line), the mode's commentary to
		// stderr, so the plan stays clean and comparable
		modes.SetPlanner(stdout)
		defer modes.SetPlanner(nil)
		out = stderr
	}

	code := runMode(arg, out, stderr, cfg)
	if dryRun {
		fmt.Fprintf(stderr, "mikrotik-routing: dry run - %d request(s) planned, nothing was sent\n",
			modes.PlannedRequests())
	}
	return code
}

// runMode executes the selected mode (the second half of the bash case statement).
func runMode(arg string, out, stderr io.Writer, cfg config.Config) int {
	switch arg {
	case "--print-rsc":
		if err := modes.PrintRSC(out, cfg); err != nil {
			fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			return exitFailed
		}
		return exitOK
	case "--verify":
		if err := modes.Verify(out, cfg); err != nil {
			fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			return exitFailed
		}
		return exitOK
	case "--update", "--update-only":
		if err := modes.Update(out, cfg); err != nil {
			if !errors.Is(err, modes.ErrFailed) {
				fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			}
			return exitFailed
		}
		return exitOK
	case "--test":
		return runAcceptance(out, stderr, cfg)
	case "--cleanup":
		if err := modes.Cleanup(out, cfg); err != nil {
			if !errors.Is(err, modes.ErrFailed) {
				fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			}
			return exitFailed
		}
		return exitOK
	default: // --setup, --all
		if err := modes.Setup(out, cfg); err != nil {
			if !errors.Is(err, modes.ErrFailed) {
				fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			}
			return exitFailed
		}
		// bash: main_setup || exit 1; show_objects; main_test
		if err := modes.Objects(out, cfg); err != nil {
			fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
			return exitFailed
		}
		return runAcceptance(out, stderr, cfg)
	}
}

// runAcceptance runs the acceptance checks. The bash script returns the number of
// failed checks as its exit code, and so does this.
func runAcceptance(out, stderr io.Writer, cfg config.Config) int {
	fails, err := modes.Test(out, cfg)
	if err != nil {
		fmt.Fprintf(stderr, "mikrotik-routing: %v\n", err)
		return exitFailed
	}
	return fails
}

// splitDryRun removes the --dry-run modifier. It can be combined with any mode:
// "mikrotik-routing --setup --dry-run" and "mikrotik-routing --dry-run --setup"
// mean the same. The flag is an addition to the bash CLI, which has no dry run.
func splitDryRun(args []string) (dryRun bool, rest []string) {
	for _, a := range args {
		if a == "--dry-run" {
			dryRun = true
			continue
		}
		rest = append(rest, a)
	}
	return dryRun, rest
}

// usage prints the help text: the modes, the credentials note and the build
// requirement. It follows the layout of the bash original, which this binary
// replaces.
func usage(w io.Writer) {
	fmt.Fprint(w, usageText)
}

const usageText = `Usage
  mikrotik-routing              # full setup + immediate IP refresh + tests
  mikrotik-routing --update     # only refresh IP lists now
  mikrotik-routing --verify     # print configured state
  mikrotik-routing --test       # acceptance tests (https from this host)
  mikrotik-routing --cleanup    # remove everything this tool created
  mikrotik-routing --print-rsc  # print the embedded RouterOS scripts
  mikrotik-routing --dry-run    # print the REST calls a mode would send

  --dry-run can be combined with any mode: --setup --dry-run, --update --dry-run,
  --cleanup --dry-run.

Credentials
  This file stores no secrets: the RouterOS login (MT_USER/MT_PASS) and the stand
  parameters are read from .env next to the binary - copy .env.example to .env and
  fill it in (there are no built-in login/password defaults, and without them the
  modes that talk to the router exit with code 2). ENV_FILE=<path> selects another
  file; values are also taken from the environment and the file overrides them.
  The RPI_*/VPS_* entries of .env are reference only (not used here).

Notes
  * Build: Go 1.22+ (go build -o mikrotik-routing ./cmd/mikrotik-routing).
    At runtime no curl and no python3 are needed.
  * The RouterOS scripts live in internal/rsc/*.rsc, are embedded into the binary
    and are pushed with the parameters of .env substituted.
  * Exit codes: 0 - ok, 1 - failed, 2 - credentials/usage, --test - number of
    failed checks.

`
