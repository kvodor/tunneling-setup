package modes

import (
	"io"

	"miktunnel/internal/config"
	"miktunnel/internal/ros"
)

// planner, when set, makes every client the modes create plan its state-changing
// requests into it instead of sending them (dry run).
var planner io.Writer

// planned counts the requests written to planner.
var planned int

// SetPlanner switches the modes into dry-run mode: the state-changing requests are
// written to w (one line per request: "METHOD /path digest=<sha>") and are not
// sent; GET requests still reach the router, because they are what makes the plan
// accurate. Pass nil to switch back to normal operation.
func SetPlanner(w io.Writer) {
	planner = w
	planned = 0
}

// PlannedRequests returns how many state-changing requests the last run planned.
func PlannedRequests() int { return planned }

// newClient returns a RouterOS client; in dry-run mode it plans instead of writing.
func newClient(cfg config.Config) *ros.Client {
	c := ros.New(cfg)
	if planner != nil {
		c.DryRun = counter{w: planner}
	}
	return c
}

// counter counts the planned requests - one line per request.
type counter struct{ w io.Writer }

func (c counter) Write(p []byte) (int, error) {
	planned++
	return c.w.Write(p)
}
