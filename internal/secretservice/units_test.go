//go:build linux

package secretservice

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTemplatesMatchContrib ensures the embedded templates stay in sync with
// the reference files shipped in contrib/secret-service/.
func TestTemplatesMatchContrib(t *testing.T) {
	for _, tc := range []struct {
		file string
		tmpl string
	}{
		{"gopass-secret-service.service", systemdUnitTemplate},
		{"org.freedesktop.secrets.service", dbusActivationTemplate},
	} {
		got, err := os.ReadFile(filepath.Join("..", "..", "contrib", "secret-service", tc.file))
		if err != nil {
			t.Fatalf("read contrib file %s: %v", tc.file, err)
		}
		if string(got) != tc.tmpl {
			t.Fatalf("contrib/%s differs from embedded template", tc.file)
		}
	}
}

func TestRenderTemplateQuotesSpaces(t *testing.T) {
	out := renderSystemdTemplate(systemdUnitTemplate, "/opt/gopass bin/gopass")
	if !strings.Contains(out, `ExecStart="/opt/gopass bin/gopass" secret-service serve`) {
		t.Fatalf("binary path with spaces was not quoted:\n%s", out)
	}

	plain := renderSystemdTemplate(systemdUnitTemplate, "/usr/bin/gopass")
	if !strings.Contains(plain, "ExecStart=/usr/bin/gopass secret-service serve") {
		t.Fatalf("plain binary path should not be quoted:\n%s", plain)
	}

	dbusOut := renderDBusTemplate(dbusActivationTemplate, "/opt/gopass bin/gopass")
	if !strings.Contains(dbusOut, `Exec="/opt/gopass bin/gopass" secret-service serve`) {
		t.Fatalf("D-Bus binary path with spaces was not quoted:\n%s", dbusOut)
	}
}

func TestQuoteSystemdAndDBusSeparation(t *testing.T) {
	// Systemd must escape % and $ and quote ; and leading special prefixes,
	// whereas D-Bus Exec= must keep % and $ untouched.
	bin := "/opt/100%/$HOME/a;b/gopass"

	sd := renderSystemdTemplate(systemdUnitTemplate, bin)
	if !strings.Contains(sd, `ExecStart="/opt/100%%/$$HOME/a;b/gopass" secret-service serve`) {
		t.Fatalf("systemd template did not escape %%/$$/;: \n%s", sd)
	}

	db := renderDBusTemplate(dbusActivationTemplate, bin)
	if !strings.Contains(db, `Exec="/opt/100%/$HOME/a;b/gopass" secret-service serve`) {
		t.Fatalf("D-Bus template corrupted %%/$$ or failed to quote ;:\n%s", db)
	}

	// Leading systemd command prefixes must be quoted when passed to quoteSystemdArg.
	for _, prefix := range []string{"@bin", "-bin", "+bin", "!bin", ":bin"} {
		got := quoteSystemdArg(prefix)
		if !strings.HasPrefix(got, `"`) || !strings.HasSuffix(got, `"`) {
			t.Errorf("quoteSystemdArg(%q) = %q, want quoted", prefix, got)
		}
	}
}

func TestInstallRejectsUnsafeBinaryPaths(t *testing.T) {
	dir := t.TempDir()
	paths := InstallPaths{
		SystemdUnit:    filepath.Join(dir, "systemd", "user", systemdUnitName),
		DBusActivation: filepath.Join(dir, "dbus-1", "services", dbusServiceName),
	}

	badPaths := []string{
		"gopass",
		"./gopass",
		"../usr/bin/gopass",
		"/usr/bin/gopass\nExecStartPre=/bin/evil",
		"/usr/bin/gopass\rExecStartPre=/bin/evil",
		"/usr/bin/gopass\x00evil",
		"/usr/bin/gopass (deleted)",
	}

	for _, bin := range badPaths {
		if _, err := Install(paths, bin); err == nil {
			t.Errorf("Install accepted unsafe binary path %q, want error", bin)
		}
	}
}

func TestInstallRefusesSymlinkAndSetsRestrictiveModes(t *testing.T) {
	dir := t.TempDir()
	canary := filepath.Join(dir, "canary")
	if err := os.WriteFile(canary, []byte("untouched"), 0o600); err != nil {
		t.Fatalf("write canary: %v", err)
	}

	unitDir := filepath.Join(dir, "systemd", "user")
	if err := os.MkdirAll(unitDir, 0o700); err != nil {
		t.Fatalf("mkdir unitDir: %v", err)
	}
	unitPath := filepath.Join(unitDir, systemdUnitName)
	if err := os.Symlink(canary, unitPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	paths := InstallPaths{
		SystemdUnit:    unitPath,
		DBusActivation: filepath.Join(dir, "dbus-1", "services", dbusServiceName),
	}

	if _, err := Install(paths, "/usr/bin/gopass"); err == nil {
		t.Fatal("Install succeeded over symlink target, want error")
	}

	gotCanary, err := os.ReadFile(canary)
	if err != nil {
		t.Fatalf("read canary: %v", err)
	}
	if string(gotCanary) != "untouched" {
		t.Fatalf("symlink target was overwritten: %q", gotCanary)
	}
}

func TestInstallUninstall(t *testing.T) {
	dir := t.TempDir()
	paths := InstallPaths{
		SystemdUnit:    filepath.Join(dir, "systemd", "user", systemdUnitName),
		DBusActivation: filepath.Join(dir, "dbus-1", "services", dbusServiceName),
	}

	written, err := Install(paths, "/usr/bin/gopass")
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(written) != 2 {
		t.Fatalf("wrote %d files, want 2", len(written))
	}

	// Verify restrictive directory (0o700) and file (0o600) permissions.
	for _, p := range written {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 0600", p, fi.Mode().Perm())
		}
		dfi, err := os.Stat(filepath.Dir(p))
		if err != nil {
			t.Fatalf("stat dir %s: %v", filepath.Dir(p), err)
		}
		if dfi.Mode().Perm() != 0o700 {
			t.Errorf("%s dir mode = %o, want 0700", filepath.Dir(p), dfi.Mode().Perm())
		}
	}

	body, err := os.ReadFile(paths.SystemdUnit)
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	if strings.Contains(string(body), binaryPlaceholder) {
		t.Fatal("placeholder was not substituted")
	}
	for _, want := range []string{
		"/usr/bin/gopass secret-service serve",
		"UMask=0077",
		"NoNewPrivileges=yes",
		"LockPersonality=yes",
	} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("unit missing %q:\n%s", want, body)
		}
	}

	dbusBody, err := os.ReadFile(paths.DBusActivation)
	if err != nil {
		t.Fatalf("read dbus activation: %v", err)
	}
	if !strings.Contains(string(dbusBody), "SystemdService="+systemdUnitName) {
		t.Fatalf("dbus activation missing SystemdService:\n%s", dbusBody)
	}

	// Uninstalling removes both files.
	removed, err := Uninstall(paths)
	if err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if len(removed) != 2 {
		t.Fatalf("removed %d files, want 2", len(removed))
	}

	// A second uninstall is a no-op, not an error.
	removed, err = Uninstall(paths)
	if err != nil {
		t.Fatalf("second Uninstall: %v", err)
	}
	if len(removed) != 0 {
		t.Fatalf("second Uninstall removed %d files, want 0", len(removed))
	}
}
