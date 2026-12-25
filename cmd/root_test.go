package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/McKean/aiquokka/internal/usage"
)

func TestVersionFlagPrintsVersion(t *testing.T) {
	root := newRootCmd()
	var out strings.Builder
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"--version"})
	if err := root.Execute(); err != nil {
		t.Fatalf("--version exited with error: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, versionString()) {
		t.Fatalf("--version printed %q, want it to contain %q", got, versionString())
	}
}

func TestVersionStringPrefersStampedVersion(t *testing.T) {
	defer func(v string) { version = v }(version)
	version = "v1.2.3"
	if got := versionString(); got != "v1.2.3" {
		t.Fatalf("versionString() = %q, want %q", got, "v1.2.3")
	}
}

func TestAgyJSONNoRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	const script = `#!/bin/sh
[ "$*" = "usage --json" ] || exit 2
echo '{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Pool","buckets":[{"id":"weekly"}]}]}}}'
`
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	defer func(j, n bool) { jsonOut, noRefresh = j, n }(jsonOut, noRefresh)
	root := newRootCmd()
	root.SetArgs([]string{"agy", "--json", "--no-refresh"})
	var err error
	out := captureStdout(t, func() { err = root.Execute() })
	if err != nil {
		t.Fatal(err)
	}
	var report usage.Report
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Provider != "Antigravity" || len(report.Windows) != 1 || report.Windows[0].ID != "pool/weekly" {
		t.Fatalf("unexpected agy JSON: %s (%v)", out, err)
	}
}
