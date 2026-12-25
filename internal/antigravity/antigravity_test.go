package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/McKean/aiquokka/internal/usage"
)

func stubAgy(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
}

func fetchGroups(t *testing.T, body []byte) (*usage.Report, error) {
	t.Helper()
	stubAgy(t, `
[ "$*" = "usage --json" ] || exit 2
echo warning >&2
echo '{"status":"SUCCESS","command":{"data":`+string(body)+`}}'
`)
	return Fetch(t.Context())
}

func TestFetchWindowIDsAndLengths(t *testing.T) {
	body := []byte(`{
		"groups": [
			{
				"name": "Gemini Models",
				"buckets": [
					{
						"id": "gemini-weekly",
						"name": "Weekly Limit Remaining",
						"window": "weekly",
						"remaining_fraction": 0.93,
						"reset_time": "2026-11-19T18:29:53Z"
					},
					{
						"id": "gemini-5h",
						"name": "Five Hour Limit Remaining",
						"window": "5h",
						"remaining_fraction": 0.85,
						"reset_time": "2026-11-13T09:06:05Z"
					}
				]
			},
			{
				"name": "Gemini 4 Argon",
				"buckets": [
					{
						"id": "gemini-argon-wtu-weekly",
						"name": "Gemini 4 Argon Weekly Limit",
						"window": "weekly",
						"remaining_fraction": 0,
						"reset_time": "2026-11-14T13:03:20Z"
					},
					{
						"id": "extra-daily",
						"name": "Daily Limit Remaining",
						"window": "daily",
						"remaining_fraction": 0.5
					}
				]
			},
			{
				"name": "Claude and GPT models",
				"buckets": [{"id": "claude-gpt", "window": "5h", "remaining_fraction": 1}]
			}
		]
	}`)

	report, err := fetchGroups(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 5 {
		t.Fatalf("got %d windows, want 5", len(report.Windows))
	}

	if report.Provider != "Antigravity" || report.Plan != "Usage" || report.Account != nil {
		t.Fatalf("unexpected report: %+v", report)
	}
	if w := report.Windows[4]; w.ID != "claude-and-gpt-models/claude-gpt" || w.Model != "" || w.Label != "Claude and GPT models - 5h" {
		t.Errorf("Claude pool = %+v", w)
	}
	w0 := report.Windows[0]
	if w0.Model != "" || w0.ResetsAt.Format(time.RFC3339) != "2026-11-19T18:29:53Z" {
		t.Errorf("Gemini pool = %+v", w0)
	}
	if w0.ID != "gemini-models/weekly-limit-remaining" {
		t.Errorf("w0.ID = %q", w0.ID)
	}
	if w0.Label != "Gemini Models - Weekly" {
		t.Errorf("w0.Label = %q", w0.Label)
	}
	if w0.Duration != 7*24*time.Hour {
		t.Errorf("w0.Duration = %v", w0.Duration)
	}
	if w0.UsedPercent == nil || *w0.UsedPercent < 6.9 || *w0.UsedPercent > 7.1 {
		t.Errorf("w0.UsedPercent = %v", w0.UsedPercent)
	}

	w1 := report.Windows[1]
	if w1.ID != "gemini-models/five-hour-limit-remaining" {
		t.Errorf("w1.ID = %q", w1.ID)
	}
	if w1.Label != "Gemini Models - 5h" {
		t.Errorf("w1.Label = %q", w1.Label)
	}
	if w1.Duration != 5*time.Hour {
		t.Errorf("w1.Duration = %v", w1.Duration)
	}

	w2 := report.Windows[2]
	if w2.UsedPercent == nil || *w2.UsedPercent != 100 {
		t.Errorf("w2.UsedPercent = %v, want 100", w2.UsedPercent)
	}

	if w2.ID != "gemini-4-argon/gemini-4-argon-weekly-limit" || w2.Label != "Gemini 4 Argon - Weekly" || w2.Model != "" {
		t.Errorf("w2 = %+v", w2)
	}
	w3 := report.Windows[3]
	if w3.Label != "Gemini 4 Argon - Daily Limit" || w3.Duration != 0 || w3.Model != "" {
		t.Errorf("w3 = %+v", w3)
	}
	for _, w := range report.Windows[3:] {
		if w.UsedPercent != nil {
			t.Errorf("%s: usage without a reset should be unknown", w.ID)
		}
	}
}

func TestFetchSkipsDisabledBuckets(t *testing.T) {
	body := []byte(`{
		"groups": [{
			"name": "Gemini Models",
			"buckets": [
				{
					"id": "gemini-weekly",
					"name": "Weekly Limit Remaining",
					"window": "weekly",
					"remaining_fraction": 0.4
				},
				{
					"id": "gemini-5h",
					"name": "Five Hour Limit Remaining",
					"window": "5h",
					"remaining_fraction": 1,
					"disabled": true
				}
			]
		}]
	}`)

	report, err := fetchGroups(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 1 {
		t.Fatalf("got %d windows, want 1 (disabled 5h bucket must be omitted): %+v", len(report.Windows), report.Windows)
	}
	if report.Windows[0].ID != "gemini-models/weekly-limit-remaining" {
		t.Errorf("window ID = %q", report.Windows[0].ID)
	}
}

func TestFetchAllDisabledReportsFact(t *testing.T) {
	body := []byte(`{
		"groups": [{
			"name": "Gemini Models",
			"buckets": [{
				"id": "gemini-5h",
				"name": "Five Hour Limit Remaining",
				"window": "5h",
				"remaining_fraction": 1,
				"disabled": true
			}]
		}]
	}`)

	report, err := fetchGroups(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 0 {
		t.Fatalf("Windows = %+v, want 0", report.Windows)
	}
	if len(report.Extra) != 1 || report.Extra[0].Label != "Usage" {
		t.Fatalf("Extra = %+v, want disabled usage fact", report.Extra)
	}
}

func TestFetchAbsentVsZeroRemainingFractionAndMalformed(t *testing.T) {
	body := []byte(`{
		"groups": [{
			"name": "Gemini Models",
			"buckets": [
				{"id": "absent", "name": "Absent Fraction", "window": "weekly", "reset_time": "2026-11-14T13:03:20Z"},
				{"id": "null-frac", "name": "Null Fraction", "window": "5h", "remaining_fraction": null, "reset_time": "2026-11-14T13:03:20Z"},
				{"id": "zero", "name": "Zero Fraction", "window": "5h", "remaining_fraction": 0, "reset_time": "2026-11-14T13:03:20Z"},
				{"id": "over", "name": "Over Fraction", "window": "5h", "remaining_fraction": 1.5, "reset_time": "2026-11-14T13:03:20Z"},
				{"id": "under", "name": "Under Fraction", "window": "5h", "remaining_fraction": -0.5, "reset_time": "2026-11-14T13:03:20Z"},
				{"id": "unstarted", "window": "5h", "remaining_fraction": 0},
				{"id": "invalid", "window": "5h", "remaining_fraction": 0, "reset_time": "invalid"}
			]
		}]
	}`)

	report, err := fetchGroups(t, body)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 7 {
		t.Fatalf("got %d windows, want 7", len(report.Windows))
	}
	for _, w := range report.Windows[5:] {
		if w.UsedPercent != nil {
			t.Errorf("%s: zero fraction without a valid reset should be unknown", w.ID)
		}
	}
	if report.Windows[0].UsedPercent != nil {
		t.Errorf("absent remaining_fraction UsedPercent = %v, want nil", *report.Windows[0].UsedPercent)
	}
	if report.Windows[1].UsedPercent != nil {
		t.Errorf("null remaining_fraction UsedPercent = %v, want nil", *report.Windows[1].UsedPercent)
	}
	if report.Windows[2].UsedPercent == nil || *report.Windows[2].UsedPercent != 100 {
		t.Errorf("zero remaining_fraction UsedPercent = %v, want 100", report.Windows[2].UsedPercent)
	}
	if report.Windows[3].UsedPercent == nil || *report.Windows[3].UsedPercent != 0 {
		t.Errorf("over remaining_fraction UsedPercent = %v, want 0", report.Windows[3].UsedPercent)
	}
	if report.Windows[4].UsedPercent == nil || *report.Windows[4].UsedPercent != 100 {
		t.Errorf("under remaining_fraction UsedPercent = %v, want 100", report.Windows[4].UsedPercent)
	}

	// Empty/malformed bucket envelope returns an error instead of empty [] success.
	for _, bad := range []string{`{}`, `{"groups":[{"name":"X","buckets":[{}]}]}`} {
		if _, err := fetchGroups(t, []byte(bad)); err == nil {
			t.Errorf("fetchGroups(%s) succeeded, want error", bad)
		}
	}
}

func TestFetchOlderCLI(t *testing.T) {
	for _, failure := range []string{
		`echo 'unknown command "usage" for "agy"' >&2; exit 1`,
		`echo 'Usage:
  agy [flags]
  login   Sign in'; exit 0`,
		`printf '%s\n' 'Error: unexpected argument "usage".' 'Prompts are read only from -p/--print, -i/--prompt-interactive, or stdin, so this argument would have been ignored.' >&2; exit 2`,
	} {
		stubAgy(t, `
if [ "$*" = "usage --json" ]; then
  : > "$0.tried"
`+failure+`
fi
[ -f "$0.tried" ] || exit 3
[ "$*" = "-p /usage --output-format json" ] || exit 2
echo '{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Pool","buckets":[{"id":"weekly"}]}]}}}'
`)
		report, err := Fetch(t.Context())
		if err != nil || len(report.Windows) != 1 || report.Windows[0].ID != "pool/weekly" {
			t.Fatalf("fallback: report=%+v err=%v", report, err)
		}
	}
}

func TestFetchErrors(t *testing.T) {
	for _, tt := range []struct {
		name, script  string
		notConfigured bool
	}{
		{"missing", "", true},
		{"login", `echo 'Please sign in PRIVATE' >&2; exit 1`, true},
		{"unauthenticated", `echo '{"status":"UNAUTHENTICATED","message":"PRIVATE"}'`, true},
		{"failed", `echo '{"status":"ERROR","message":"PRIVATE","command":{"data":{"groups":[{"name":"Pool","buckets":[{"id":"weekly"}]}]}}}'`, false},
		{"invalid", `echo PRIVATE`, false},
		{"exit", `echo PRIVATE >&2; exit 1`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.script == "" {
				t.Setenv("PATH", t.TempDir())
			} else {
				stubAgy(t, `
if [ "$*" != "usage --json" ]; then
 echo '{"status":"SUCCESS","command":{"data":{"groups":[{"name":"Pool","buckets":[{"id":"weekly"}]}]}}}'
 exit 0
fi
`+tt.script)
			}
			_, err := Fetch(t.Context())
			if err == nil || usage.IsNotConfigured(err) != tt.notConfigured || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestFetchTimeout(t *testing.T) {
	stubAgy(t, "exec /bin/sleep 5")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := Fetch(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout: %v", err)
	}
}
