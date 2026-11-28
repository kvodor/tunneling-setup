// Package modes implements the script modes (--print-rsc, --verify, --update, ...).
package modes

import (
	"fmt"
	"io"

	"miktunnel/internal/config"
	"miktunnel/internal/routing"
	"miktunnel/internal/rsc"
)

// PrintRSC prints the embedded RouterOS scripts parameterised with the values in
// effect. Headers and the blank lines between the blocks are stable, so the output
// can be diffed between runs.
//
// No credentials and no network are needed: the texts come from the binary itself.
func PrintRSC(w io.Writer, cfg config.Config, routes *routing.Config) error {
	for i, name := range rsc.Names {
		text, err := rsc.Render(name, cfg, routes)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "########## %s (RouterOS) ##########\n", name); err != nil {
			return err
		}
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		if i < len(rsc.Names)-1 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
	}
	return nil
}
