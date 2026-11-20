package report

import (
	"bytes"
	"strings"
	"testing"

	"miktunnel/internal/config"
)

func TestHelpersANSI(t *testing.T) {
	var buf bytes.Buffer
	p := Printer{W: &buf}
	p.OK("ok %d", 1)
	p.Warn("warn %s", "me")
	p.Err("err")
	p.Hdr("Section")

	want := "\033[32mok 1\033[0m\n" +
		"\033[33mwarn me\033[0m\n" +
		"\033[31merr\033[0m\n" +
		"\n\033[1m== Section ==\033[0m\n"
	if got := buf.String(); got != want {
		t.Fatalf("helpers output = %q, want %q", got, want)
	}
}

func TestShowEnvFormat(t *testing.T) {
	cfg := config.Default("/home/user/.env")
	cfg.Found = true
	cfg.User = "admin"
	cfg.Pass = "topsecret"

	var buf bytes.Buffer
	Printer{W: &buf}.ShowEnv(cfg)

	want := "   env file: /home/user/.env\n" +
		"   settings: http://192.168.88.1/rest (user admin, password ***) | LAN 192.168.88.0/24 | tunnel gw 192.168.88.186\n" +
		"             table vpn | list vpn-dst | staging vpn-stage | refresh 04:30:00\n"
	if got := buf.String(); got != want {
		t.Fatalf("ShowEnv = %q, want %q", got, want)
	}
}

func TestShowEnvMissingFile(t *testing.T) {
	cfg := config.Default("/missing/.env") // Found stays false

	var buf bytes.Buffer
	Printer{W: &buf}.ShowEnv(cfg)

	want := "\033[33m   env file: /missing/.env not found - using built-in defaults (see .env.example)\033[0m\n" +
		"   settings: http://192.168.88.1/rest (user , password ***) | LAN 192.168.88.0/24 | tunnel gw 192.168.88.186\n" +
		"             table vpn | list vpn-dst | staging vpn-stage | refresh 04:30:00\n"
	if got := buf.String(); got != want {
		t.Fatalf("ShowEnv = %q, want %q", got, want)
	}
}

func TestShowEnvMasksPassword(t *testing.T) {
	cfg := config.Default("/x/.env")
	cfg.Found = true
	cfg.User = "admin"
	cfg.Pass = "s3cr3t-value"

	var buf bytes.Buffer
	Printer{W: &buf}.ShowEnv(cfg)
	out := buf.String()

	if strings.Contains(out, cfg.Pass) {
		t.Fatalf("ShowEnv printed the password: %q", out)
	}
	if !strings.Contains(out, "password ***") {
		t.Fatalf("ShowEnv does not print the mask: %q", out)
	}
}
