package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

// clearEnv makes the tests independent of the environment the test run started in
// (bash reads .env on top of the environment, and so does Load).
func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range knownKeys {
		t.Setenv(key, "")
	}
}

func TestLoadEnv(t *testing.T) {
	clearEnv(t)
	path := writeFile(t, ".env", ""+
		"# comment line\r\n"+
		"MT_HOST=10.1.2.3\r\n"+
		"export MT_USER='adm in'\r\n"+
		"  MT_PASS=\"secret\"  \r\n"+
		"TABLE=\r\n"+
		"SYNC_INTERVAL=7m\r\n"+
		"RPI_HOST=192.168.88.186\r\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Found {
		t.Error("Found = false, want true")
	}
	if cfg.Path != path {
		t.Errorf("Path = %q, want %q", cfg.Path, path)
	}

	checks := []struct {
		name string
		got  string
		want string
	}{
		{"Host", cfg.Host, "10.1.2.3"},
		{"User (quotes stripped)", cfg.User, "adm in"},
		{"Pass (CRLF stripped)", cfg.Pass, "secret"},
		{"Table (empty value falls back to the default)", cfg.Table, DefaultTable},
		{"SyncInterval", cfg.SyncInterval, "7m"},
		{"LANSubnet (absent key keeps the default)", cfg.LANSubnet, DefaultLANSubnet},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if strings.ContainsRune(cfg.Pass, '\r') {
		t.Error("Pass still contains a CR byte")
	}
}

func TestLoadMissingFile(t *testing.T) {
	clearEnv(t)
	cfg, err := Load(filepath.Join(t.TempDir(), "absent.env"))
	if err != nil {
		t.Fatalf("Load of a missing file must not fail: %v", err)
	}
	if cfg.Found {
		t.Error("Found = true, want false")
	}
	if cfg.Host != DefaultHost || cfg.TunnelGW != DefaultTunnelGW || cfg.Table != DefaultTable ||
		cfg.DstList != DefaultDstList || cfg.StageList != DefaultStageList ||
		cfg.SchedTime != DefaultSchedTime || cfg.SyncInterval != DefaultSyncInterval {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	if cfg.User != "" || cfg.Pass != "" {
		t.Errorf("credentials must stay empty without .env, got user %q pass %q", cfg.User, cfg.Pass)
	}
}

func TestLoadIgnoresUnknownKeys(t *testing.T) {
	clearEnv(t)
	path := writeFile(t, ".env", "RPI_PASS=gfhjkm\nVPS_PASS=secret\nLOCAL_HOST=192.168.88.28\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Host != DefaultHost || cfg.Table != DefaultTable {
		t.Errorf("stand defaults changed by unknown keys: %+v", cfg)
	}
	if cfg.User != "" || cfg.Pass != "" {
		t.Errorf("unknown keys must not fill credentials: user %q pass %q", cfg.User, cfg.Pass)
	}
}

// bash sources .env on top of the shell environment, so values may also come from
// the environment - e.g. "MT_USER=... MT_PASS=... ./mikrotik-routing --verify".
func TestLoadFromEnvironment(t *testing.T) {
	clearEnv(t)
	t.Setenv("MT_USER", "envuser")
	t.Setenv("MT_PASS", "envpass")
	t.Setenv("TABLE", "env-table")

	cfg, err := Load(filepath.Join(t.TempDir(), "absent.env"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Found {
		t.Error("Found = true, want false")
	}
	if cfg.User != "envuser" || cfg.Pass != "envpass" {
		t.Errorf("credentials from the environment not used: user %q pass %q", cfg.User, cfg.Pass)
	}
	if cfg.Table != "env-table" {
		t.Errorf("Table = %q, want %q", cfg.Table, "env-table")
	}
	if cfg.Host != DefaultHost {
		t.Errorf("Host = %q, want the default %q", cfg.Host, DefaultHost)
	}
}

func TestFileOverridesEnvironment(t *testing.T) {
	clearEnv(t)
	t.Setenv("TABLE", "env-table")
	path := writeFile(t, ".env", "TABLE=file-table\nMT_USER=fileuser\nMT_PASS=filepass\n")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Table != "file-table" {
		t.Errorf("Table = %q, want the file value %q", cfg.Table, "file-table")
	}
	if cfg.User != "fileuser" {
		t.Errorf("User = %q, want the file value %q", cfg.User, "fileuser")
	}
}

func TestResolvePath(t *testing.T) {
	t.Run("ENV_FILE wins", func(t *testing.T) {
		t.Setenv("ENV_FILE", "/tmp/custom.env")
		got, err := ResolvePath()
		if err != nil {
			t.Fatalf("ResolvePath: %v", err)
		}
		if got != "/tmp/custom.env" {
			t.Errorf("ResolvePath = %q, want %q", got, "/tmp/custom.env")
		}
	})

	t.Run("default is .env next to the executable", func(t *testing.T) {
		t.Setenv("ENV_FILE", "")
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable: %v", err)
		}
		got, err := ResolvePath()
		if err != nil {
			t.Fatalf("ResolvePath: %v", err)
		}
		if want := filepath.Join(filepath.Dir(exe), DefaultFileName); got != want {
			t.Errorf("ResolvePath = %q, want %q", got, want)
		}
	})
}

func TestRequireCredentials(t *testing.T) {
	path := "/srv/mikrotik/.env"
	tests := []struct {
		name    string
		user    string
		pass    string
		wantErr bool
	}{
		{"both set", "admin", "secret", false},
		{"no user", "", "secret", true},
		{"no pass", "admin", "", true},
		{"neither", "", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Config{Path: path, User: tt.user, Pass: tt.pass}.RequireCredentials()
			if (err != nil) != tt.wantErr {
				t.Fatalf("RequireCredentials error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil {
				return
			}
			want := "RouterOS credentials are not set: fill MT_USER/MT_PASS in " + path + " (template: .env.example)"
			if err.Error() != want {
				t.Errorf("message = %q, want %q", err.Error(), want)
			}
		})
	}
}

func TestREST(t *testing.T) {
	cfg := Default("/x")
	if got, want := cfg.REST(), "http://192.168.88.1/rest"; got != want {
		t.Errorf("REST = %q, want %q", got, want)
	}
	cfg.Host = "10.0.0.1"
	if got, want := cfg.REST(), "http://10.0.0.1/rest"; got != want {
		t.Errorf("REST = %q, want %q", got, want)
	}
}
