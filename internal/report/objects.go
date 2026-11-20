package report

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"miktunnel/internal/config"
)

// DataSource is the read-only view of the router the report needs; *ros.Client
// implements it.
type DataSource interface {
	List(path string) ([]map[string]any, error)
	Count(path string) (int, error)
}

// Objects prints the routing table, the default route of the tunnel table, the
// firewall rules carrying the tag, the scripts/schedulers and the leftover files
// on the router (bash: show_objects).
func (p Printer) Objects(src DataSource, cfg config.Config) error {
	p.Hdr("Routing")

	fmt.Fprintln(p.W, "-- /routing table --")
	tables, err := src.List("/routing/table")
	if err != nil {
		return err
	}
	for _, t := range tables {
		fmt.Fprintf(p.W, "    %s fib=%s\n", py(t["name"]), py(t["fib"]))
	}

	fmt.Fprintf(p.W, "-- default route in table %s --\n", cfg.Table)
	routes, err := src.List("/ip/route?routing-table=" + cfg.Table)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if getStr(r, "dst-address") == "0.0.0.0/0" {
			fmt.Fprintf(p.W, "    %s via %s active=%s\n",
				getStr(r, "dst-address"), getStr(r, "gateway"), getStr(r, "active"))
		}
	}

	fmt.Fprintf(p.W, "-- routes in main table via %s (must be 0) --\n", cfg.TunnelGW)
	mainRoutes, err := src.List("/ip/route?routing-table=main")
	if err != nil {
		return err
	}
	var viaGW []map[string]any
	for _, r := range mainRoutes {
		if getStr(r, "gateway") == cfg.TunnelGW {
			viaGW = append(viaGW, r)
		}
	}
	fmt.Fprintf(p.W, "    %d route(s)\n", len(viaGW))
	for i, r := range viaGW {
		if i == 5 { // bash: d[:5]
			break
		}
		fmt.Fprintf(p.W, "       %s\n", getStr(r, "dst-address"))
	}

	p.Hdr("Firewall rules tagged '%s'", config.Tag)
	for _, kind := range []string{"mangle", "raw", "filter"} {
		fmt.Fprintf(p.W, "-- %s --\n", kind)
		rules, err := src.List("/ip/firewall/" + kind)
		if err != nil {
			return err
		}
		for i, r := range rules {
			comment := getStr(r, "comment")
			if !strings.Contains(comment, config.Tag) {
				continue
			}
			// an empty routing mark prints as an empty field, hence the double space
			fmt.Fprintf(p.W, "    %d %s %s %s %s %s\n", i, py(r[".id"]),
				getStr(r, "chain"), getStr(r, "action"), getStr(r, "new-routing-mark"), comment)
		}
	}

	p.Hdr("Scripts and scheduler")
	scripts, err := src.List("/system/script")
	if err != nil {
		return err
	}
	for _, s := range scripts {
		name := getStr(s, "name")
		if strings.HasPrefix(name, "vpn-") || strings.HasPrefix(name, "update-vpn") {
			fmt.Fprintf(p.W, "    %s runs=%s src-bytes=%d\n",
				name, py(s["run-count"]), utf8.RuneCountInString(getStr(s, "source")))
		}
	}

	schedulers, err := src.List("/system/scheduler")
	if err != nil {
		return err
	}
	for _, s := range schedulers {
		name := getStr(s, "name")
		if strings.Contains(name, "vpn") {
			fmt.Fprintf(p.W, "    %s start=%s interval=%s event=%s\n",
				name, py(s["start-time"]), py(s["interval"]), py(s["on-event"]))
		}
	}

	fmt.Fprintln(p.W, "-- leftover vpn files on the router --")
	files, err := src.List("/file")
	if err != nil {
		return err
	}
	var names []string
	for _, f := range files {
		if name := getStr(f, "name"); strings.Contains(name, "vpn") {
			names = append(names, name)
		}
	}
	fmt.Fprintf(p.W, "    %d file(s) %s\n", len(names), pyList(names))
	return nil
}

// Lists prints the sizes of the managed and the legacy address lists (bash:
// show_lists). The names are hard-coded exactly like in bash, which does not use
// DST_LIST/STAGE_LIST here either.
func (p Printer) Lists(src DataSource) error {
	p.Hdr("Address lists")
	for _, name := range []string{
		"vpn-dst", "vpn-youtube", "vpn-instagram", "vpn-telegram", "vpn-linkedin",
		"vpn-extra", "vpn-stage", "toVPN", "toVPN-Telegram", "vpn-test-list",
	} {
		n, err := src.Count("/ip/firewall/address-list?list=" + name)
		if err != nil {
			return err
		}
		fmt.Fprintf(p.W, "   %-16s %d\n", name, n)
	}
	return nil
}

// LogTail prints the router log lines whose message starts with prefix (bash:
// show_log, called as show_log_tail with "vpn-"). Like the python snippet of the
// bash version the message is cut to 180 characters and newlines are replaced by
// spaces.
func (p Printer) LogTail(src DataSource, prefix string) error {
	p.Hdr("Router log (%s*)", prefix)
	entries, err := src.List("/log")
	if err != nil {
		return err
	}
	for _, e := range entries {
		msg := getStr(e, "message")
		if !strings.HasPrefix(msg, prefix) {
			continue
		}
		msg = truncate(msg, 180)
		msg = strings.ReplaceAll(msg, "\n", " ")
		fmt.Fprintf(p.W, "    %s %s\n", py(e["time"]), msg)
	}
	return nil
}

// getStr returns a string property; a missing key gives "" like x.get(key, "")
// in the python snippets of the bash version.
func getStr(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok {
		return ""
	}
	return py(v)
}

// py renders a decoded JSON value the way print() does in the python snippets of
// the bash version: None for a missing value, numbers exactly as received. The
// goldens depend on this formatting.
func py(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case int64:
		return strconv.FormatInt(x, 10)
	case []any:
		return pyListAny(x)
	default:
		return fmt.Sprint(x)
	}
}

// pyList renders a list of strings like print() does: ['a', 'b'].
func pyList(items []string) string {
	parts := make([]string, len(items))
	for i, s := range items {
		parts[i] = "'" + s + "'"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

func pyListAny(items []any) string {
	parts := make([]string, len(items))
	for i, v := range items {
		if s, ok := v.(string); ok {
			parts[i] = "'" + s + "'"
		} else {
			parts[i] = py(v)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// truncate cuts s to n characters - python's s[:n] counts characters, not bytes.
func truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
