package usage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestWindowJSONCarriesIDAndLength(t *testing.T) {
	used := 24.0
	resets := time.Date(2026, 10, 7, 19, 0, 0, 0, time.UTC)
	r := Report{
		Provider:    "Claude",
		EvaluatedAt: resets.Add(-5 * time.Hour / 2),
		Windows: []Window{{
			ID:          "session",
			Label:       "5h",
			UsedPercent: &used,
			ResetsAt:    resets,
			Duration:    5 * time.Hour,
		}},
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"provider":"Claude","windows":[{"id":"session","label":"5h","used_percent":24,"resets_at":"2026-10-07T19:00:00Z","duration_seconds":18000,"target_percent":50}]}`
	if string(data) != want {
		t.Fatalf("JSON = %s\nwant   %s", data, want)
	}

	// Expired window (now > ResetsAt) omits target_percent.
	expired := Window{
		ID:          "session",
		Label:       "5h",
		UsedPercent: &used,
		ResetsAt:    time.Date(2000, 10, 7, 19, 0, 0, 0, time.UTC),
		Duration:    5 * time.Hour,
	}
	expData, err := json.Marshal(expired)
	if err != nil {
		t.Fatal(err)
	}
	wantExp := `{"id":"session","label":"5h","used_percent":24,"resets_at":"2000-10-07T19:00:00Z","duration_seconds":18000}`
	if string(expData) != wantExp {
		t.Fatalf("expired JSON = %s\nwant           %s", expData, wantExp)
	}
}

func TestTargetPercent(t *testing.T) {
	resets := time.Date(2026, 10, 7, 19, 0, 0, 0, time.UTC)
	dur := 5 * time.Hour
	w := Window{ResetsAt: resets, Duration: dur}

	// Start of the window: the cushion lifts the floor to 10.
	if got, ok := w.TargetPercent(resets.Add(-dur)); !ok || got != 10 {
		t.Errorf("start = %v, %v; want 10, true", got, ok)
	}
	// Middle: half the window has passed, the cushion nets to zero.
	if got, ok := w.TargetPercent(resets.Add(-dur / 2)); !ok || got != 50 {
		t.Errorf("middle = %v, %v; want 50, true", got, ok)
	}
	// Exact reset instant: still within window, ceiling 90.
	if got, ok := w.TargetPercent(resets); !ok || got != 90 {
		t.Errorf("at reset = %v, %v; want 90, true", got, ok)
	}
	// Past the reset (expired window): omitted.
	if got, ok := w.TargetPercent(resets.Add(time.Nanosecond)); ok {
		t.Errorf("past reset = %v, %v; want omitted (false)", got, ok)
	}
	// Before the window starts: clamped to 10.
	if got, ok := w.TargetPercent(resets.Add(-2 * dur)); !ok || got != 10 {
		t.Errorf("before start = %v, %v; want 10, true", got, ok)
	}
	// Missing duration: no target, do not guess.
	if _, ok := (Window{ResetsAt: resets}).TargetPercent(resets); ok {
		t.Error("missing duration must have no target")
	}
	// Missing reset: no target either.
	if _, ok := (Window{Duration: dur}).TargetPercent(resets); ok {
		t.Error("missing resets_at must have no target")
	}
}

func TestReportEvaluatedAtDeterministicJSONAndYAML(t *testing.T) {
	used := 20.0
	resets := time.Date(2026, 10, 7, 19, 0, 0, 0, time.UTC)
	r := Report{
		Provider:    "Claude",
		EvaluatedAt: resets.Add(-2 * time.Hour),
		Windows: []Window{
			{ID: "session", Label: "5h", UsedPercent: &used, ResetsAt: resets, Duration: 5 * time.Hour},
			{ID: "expired", Label: "Expired", UsedPercent: &used, ResetsAt: resets.Add(-3 * time.Hour), Duration: 5 * time.Hour},
		},
	}

	j1, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(j1) != string(j2) {
		t.Fatalf("JSON not deterministic:\n%s\nvs\n%s", j1, j2)
	}
	if !strings.Contains(string(j1), `"target_percent":58`) {
		t.Fatalf("expected target_percent 58 in %s", j1)
	}
	if strings.Count(string(j1), `"target_percent"`) != 1 {
		t.Fatalf("expired window must omit target_percent: %s", j1)
	}

	y1, err := yaml.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	y2, err := yaml.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(y1) != string(y2) {
		t.Fatalf("YAML not deterministic:\n%s\nvs\n%s", y1, y2)
	}
	if !strings.Contains(string(y1), "target_percent: 58") || strings.Count(string(y1), "target_percent:") != 1 {
		t.Fatalf("unexpected YAML target_percent:\n%s", y1)
	}
}

func TestClampPercent(t *testing.T) {
	if got := ClampPercent(-12.5); got != 0 {
		t.Errorf("ClampPercent(-12.5) = %v, want 0", got)
	}
	if got := ClampPercent(42.5); got != 42.5 {
		t.Errorf("ClampPercent(42.5) = %v, want 42.5", got)
	}
	if got := ClampPercent(150); got != 100 {
		t.Errorf("ClampPercent(150) = %v, want 100", got)
	}
}

// A window with no known reset or length used to print resets_at as year 1:
// omitempty never drops a time.Time.
func TestWindowJSONOmitsUnknownFieldsAndNamesPerModel(t *testing.T) {
	remaining := 110.0
	fiveHour := 12.0
	weekly := 34.0
	data, err := json.Marshal(Report{Provider: "DeepSeek", Windows: []Window{
		{ID: "balance/cny", Label: "Balance", Remaining: &remaining, Currency: "CNY"},
		{ID: "session", Label: "5h", UsedPercent: &fiveHour},
		{ID: "weekly_all", Label: "Weekly", UsedPercent: &weekly},
		{ID: "weekly_scoped", Label: "Weekly Fable", Model: "Fable"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"provider":"DeepSeek","windows":[{"id":"balance/cny","label":"Balance","remaining":110,"currency":"CNY"},{"id":"session","label":"5h","used_percent":12},{"id":"weekly_all","label":"Weekly","used_percent":34},{"id":"weekly_scoped","label":"Weekly Fable","model":"Fable"}]}`
	if string(data) != want {
		t.Fatalf("JSON = %s\nwant   %s", data, want)
	}
}

func TestWindowJSONOmitsTargetWithoutDuration(t *testing.T) {
	window := Window{ID: "session", Label: "5h", ResetsAt: time.Date(2000, 10, 7, 19, 0, 0, 0, time.UTC)}
	data, err := json.Marshal(window)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"session","label":"5h","resets_at":"2000-10-07T19:00:00Z"}`
	if string(data) != want {
		t.Fatalf("JSON = %s\nwant   %s", data, want)
	}
}

func TestWindowYAMLMatchesJSONKeys(t *testing.T) {
	used := 24.0
	data, err := yaml.Marshal(Report{Provider: "Claude", Windows: []Window{
		{ID: "session", Label: "5h", UsedPercent: &used, Duration: 5 * time.Hour},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := "provider: Claude\nwindows:\n    - id: session\n      label: 5h\n      used_percent: 24\n      duration_seconds: 18000\n"
	if string(data) != want {
		t.Fatalf("YAML =\n%s\nwant\n%s", data, want)
	}
}

// An empty report prints windows as an empty list, never null, so consumers
// always read an array; the extras stay.
func TestReportJSONEmptyWindowsIsList(t *testing.T) {
	data, err := json.Marshal(Report{Provider: "Muse", Extra: []Fact{
		{Label: "Notice", Value: "no usage yet"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"provider":"Muse","windows":[],"extra":[{"label":"Notice","value":"no usage yet"}]}`
	if string(data) != want {
		t.Fatalf("JSON = %s\nwant   %s", data, want)
	}
}

func TestReportJSONAccount(t *testing.T) {
	data, err := json.Marshal(Report{Provider: "Grok", Account: NewAccount("u-1", "a@example.com")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"account":{"id":"u-1","email":"a@example.com"}`) {
		t.Fatalf("account missing: %s", data)
	}
	if NewAccount("", "") != nil {
		t.Fatal("NewAccount with nothing known must be nil, so the key is left out")
	}
}

func TestLengthID(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                       "",
		5 * time.Hour:           "5h",
		7 * 24 * time.Hour:      "7d",
		90 * time.Minute:        "90m",
		90 * time.Second:        "90s",
		24 * time.Hour:          "1d",
		-time.Hour:              "",
		31 * 24 * time.Hour:     "31d",
		1500 * time.Millisecond: "1s",
	} {
		if got := LengthID(d); got != want {
			t.Errorf("LengthID(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Gemini 3 Pro":     "gemini-3-pro",
		"glm-5.3":          "glm-5.3",
		"  Claude / Opus ": "claude-opus",
		"":                 "",
	} {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWithoutRefresh(t *testing.T) {
	ctx := context.Background()
	if !RefreshAllowed(ctx) {
		t.Fatal("a plain context must allow refresh")
	}
	if RefreshAllowed(WithoutRefresh(ctx)) {
		t.Fatal("WithoutRefresh must forbid refresh")
	}
	err := NoRefresh("Claude", "claude")
	if !errors.Is(err, ErrNoRefresh) {
		t.Fatalf("NoRefresh does not match ErrNoRefresh: %v", err)
	}
	if IsNotConfigured(err) {
		t.Fatal("an expired token is not a missing login")
	}
	if !strings.Contains(err.Error(), "--no-refresh") || !strings.Contains(err.Error(), "`claude`") {
		t.Fatalf("message does not give the reason: %v", err)
	}
}
