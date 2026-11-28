package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// mapSource is a DataSource backed by plain maps.
type mapSource struct {
	lists  map[string][]map[string]any
	counts map[string]int
}

func (m mapSource) List(path string) ([]map[string]any, error) { return m.lists[path], nil }
func (m mapSource) Count(path string) (int, error)             { return m.counts[path], nil }

func TestLogTailFiltersTruncatesAndFlattens(t *testing.T) {
	long := strings.Repeat("я", 200) // 400 bytes, 200 characters
	entries := []map[string]any{
		{"time": "2026-11-18 04:30:37", "message": "vpn-ips-apply: done"},
		{"time": "2026-11-18 04:30:38", "message": "address list entry added by admin"},
		{"time": "2026-11-18 04:30:39", "message": "vpn-big: " + long},
		{"time": "2026-11-18 04:30:40", "message": "vpn-multi:\nsecond line"},
	}

	var buf bytes.Buffer
	src := mapSource{lists: map[string][]map[string]any{"/log": entries}}
	if err := (Printer{W: &buf}).LogTail(src, "vpn-"); err != nil {
		t.Fatalf("LogTail: %v", err)
	}
	out := buf.String()

	if !strings.Contains(out, "   2026-11-18 04:30:37 vpn-ips-apply: done\n") {
		t.Errorf("matching line not printed as expected:\n%s", out)
	}
	if strings.Contains(out, "address list entry added") {
		t.Error("a line without the prefix was printed")
	}
	if !strings.Contains(out, "vpn-multi: second line\n") {
		t.Error("newline inside the message was not replaced by a space")
	}
	// python counts characters: 180 characters, not 180 bytes
	if !strings.Contains(out, "vpn-big: "+strings.Repeat("я", 171)) {
		t.Error("message was not cut to 180 characters")
	}
	if strings.Contains(out, strings.Repeat("я", 172)) {
		t.Error("message kept more than 180 characters")
	}
}

func TestListsFormat(t *testing.T) {
	src := mapSource{counts: map[string]int{"/ip/firewall/address-list?list=vpn-dst": 178}}

	var buf bytes.Buffer
	if err := (Printer{W: &buf}).Lists(src, []string{"vpn-dst", "toVPN"}); err != nil {
		t.Fatalf("Lists: %v", err)
	}
	if !strings.Contains(buf.String(), "   vpn-dst          178\n") {
		t.Errorf("vpn-dst line has the wrong layout:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "   toVPN            0\n") {
		t.Errorf("toVPN line has the wrong layout:\n%s", buf.String())
	}
}

func TestPyFormatsLikePython(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"missing value", nil, "None"},
		{"string", "vpn", "vpn"},
		{"true", true, "True"},
		{"false", false, "False"},
		{"number", json.Number("26"), "26"},
		{"float", float64(1.5), "1.5"},
		{"list", []any{"a", "b"}, "['a', 'b']"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := py(tt.in); got != tt.want {
				t.Errorf("py(%#v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
