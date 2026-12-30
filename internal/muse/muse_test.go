package muse

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/McKean/aiquokka/internal/usage"
)

func TestReportFromMintWindows(t *testing.T) {
	resp, err := parseMint([]byte(`{
		"is_subs_active": true,
		"require_payment": false,
		"subs_tier_name": "Muse Code Power Usage",
		"api_key": "LLM|discarded",
		"subs_usage": {
			"window": {"used_percent": 24, "window_duration_mins": 300, "resets_at": 1789568145},
			"weekly": {"used_percent": 45.5, "resets_at": 1789948800}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}

	if report.Provider != "Muse" {
		t.Fatalf("Provider = %q, want Muse", report.Provider)
	}
	if report.Plan != "Muse Code Power Usage" {
		t.Fatalf("Plan = %q, want the tier name", report.Plan)
	}
	if len(report.Windows) != 2 {
		t.Fatalf("Windows = %d, want 2", len(report.Windows))
	}
	five := report.Windows[0]
	if five.ID != "5h" || five.Label != "5h" {
		t.Fatalf("rolling window id/label = %q/%q, want 5h/5h", five.ID, five.Label)
	}
	if five.UsedPercent == nil || *five.UsedPercent != 24 {
		t.Fatalf("rolling used = %v, want 24", five.UsedPercent)
	}
	if five.Duration != 5*time.Hour {
		t.Fatalf("rolling duration = %v, want 5h", five.Duration)
	}
	if want := time.Unix(1789568145, 0).UTC(); !five.ResetsAt.Equal(want) {
		t.Fatalf("rolling resets = %v, want %v", five.ResetsAt, want)
	}
	weekly := report.Windows[1]
	if weekly.ID != "weekly" || weekly.Label != "Weekly" {
		t.Fatalf("weekly id/label = %q/%q, want weekly/Weekly", weekly.ID, weekly.Label)
	}
	if weekly.UsedPercent == nil || *weekly.UsedPercent != 45.5 {
		t.Fatalf("weekly used = %v, want 45.5", weekly.UsedPercent)
	}
	if weekly.Duration != 7*24*time.Hour {
		t.Fatalf("weekly duration = %v, want 168h", weekly.Duration)
	}
}

func TestReportFromMintIdleKeepsPlan(t *testing.T) {
	// Meta omits subs_usage while the 5-hour window is idle: the plan stays,
	// and no window is invented.
	resp, err := parseMint([]byte(`{
		"is_subs_active": true,
		"subs_tier_name": "Muse Code Power Usage"
	}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}
	if report.Plan != "Muse Code Power Usage" {
		t.Fatalf("Plan = %q, want the tier name", report.Plan)
	}
	if len(report.Windows) != 0 {
		t.Fatalf("Windows = %d, want 0 (idle must not fake a 0%%)", len(report.Windows))
	}
	if len(report.Extra) != 1 || report.Extra[0].Label != "Usage" {
		t.Fatalf("Extra = %+v, want one Usage fact", report.Extra)
	}
}

func TestReportFromMintInactive(t *testing.T) {
	resp, err := parseMint([]byte(`{
		"is_subs_active": false,
		"subs_usage": {"weekly": {"used_percent": 10, "resets_at": 1789948800}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 0 {
		t.Fatalf("Windows = %d, want 0 for an inactive subscription", len(report.Windows))
	}
	if len(report.Extra) != 1 || report.Extra[0].Value != "inactive" {
		t.Fatalf("Extra = %+v, want Subscription inactive", report.Extra)
	}
}

func TestReportFromMintBillingIncomplete(t *testing.T) {
	resp, err := parseMint([]byte(`{"is_subs_active": true, "require_payment": true}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Extra) != 1 || report.Extra[0].Value != "billing incomplete" {
		t.Fatalf("Extra = %+v, want Subscription billing incomplete", report.Extra)
	}
}

func TestReportFromMintSkipsMalformedWindows(t *testing.T) {
	resp, err := parseMint([]byte(`{
		"is_subs_active": true,
		"subs_usage": {
			"window": {"used_percent": "nope", "resets_at": 1789568145},
			"weekly": {"used_percent": 12, "resets_at": "not a time"}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 1 || report.Windows[0].ID != "weekly" {
		t.Fatalf("Windows = %+v, want only the weekly window", report.Windows)
	}
	if !report.Windows[0].ResetsAt.IsZero() {
		t.Fatalf("weekly resets = %v, want unknown", report.Windows[0].ResetsAt)
	}
	if report.Windows[0].UsedPercent == nil || *report.Windows[0].UsedPercent != 12 {
		t.Fatalf("weekly used = %v, want 12", report.Windows[0].UsedPercent)
	}
}

func TestResetsAtFormats(t *testing.T) {
	want := time.Unix(1789568145, 0).UTC()
	cases := map[string]any{
		"unix seconds":     float64(1789568145),
		"unix millis":      float64(1789568145000),
		"string seconds":   "1789568145",
		"rfc3339":          "2026-09-16T14:15:45Z",
		"rfc3339 fraction": "2026-09-16T14:15:45.123Z",
	}
	for name, v := range cases {
		got := resetsAt(v)
		if strings.HasPrefix(name, "rfc3339") {
			if got.IsZero() || got.Unix() != 1789568145 {
				t.Errorf("%s: got %v, want unix 1789568145", name, got)
			}
			continue
		}
		if !got.Equal(want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	for _, v := range []any{nil, "garbage", "", -5.0, 0.0, "0", json.Number("0"), json.Number("NaN"), json.Number("Inf")} {
		if got := resetsAt(v); !got.IsZero() {
			t.Errorf("resetsAt(%v) = %v, want zero", v, got)
		}
	}
}

func TestNumberRejectsNonFiniteJSONNumber(t *testing.T) {
	for _, s := range []json.Number{"NaN", "Inf", "-Inf", "not-a-num"} {
		if got, ok := number(s); ok {
			t.Errorf("number(%q) = %v, true; want false", s, got)
		}
	}
}

func TestReportFromMintClampsFractionalDurationAndRejectsMalformedEnvelope(t *testing.T) {
	// Out-of-range percentages clamp to [0, 100]; fractional minutes preserved.
	resp, err := parseMint([]byte(`{
		"is_subs_active": true,
		"subs_usage": {
			"window": {"used_percent": -10, "window_duration_mins": 0.5, "resets_at": 0},
			"weekly": {"used_percent": 140, "resets_at": "0"}
		}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	report, err := reportFromMint(resp)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Windows) != 2 {
		t.Fatalf("windows = %+v", report.Windows)
	}
	if *report.Windows[0].UsedPercent != 0 || report.Windows[0].Duration != 30*time.Second || !report.Windows[0].ResetsAt.IsZero() {
		t.Fatalf("rolling window = %+v", report.Windows[0])
	}
	if *report.Windows[1].UsedPercent != 100 || !report.Windows[1].ResetsAt.IsZero() {
		t.Fatalf("weekly window = %+v", report.Windows[1])
	}

	// Empty/unknown envelope returns an error instead of pretending idle.
	emptyResp, err := parseMint([]byte(`{"unexpected":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reportFromMint(emptyResp); err == nil {
		t.Fatal("reportFromMint succeeded on empty envelope, want error")
	}

	// subs_usage with only malformed windows returns an error instead of idle.
	badResp, err := parseMint([]byte(`{"is_subs_active":true,"subs_usage":{"window":{"used_percent":"bad"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reportFromMint(badResp); err == nil {
		t.Fatal("reportFromMint succeeded when all reported windows were malformed, want error")
	}
}

func writeAuth(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MUSE_AUTH_PATH", path)
	return path
}

func TestLoadTokenInline(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth","access_token":"dca:test-token"}}}`)
	got, err := loadToken()
	if err != nil {
		t.Fatal(err)
	}
	if got != "dca:test-token" {
		t.Fatalf("token = %q, want the inline access token", got)
	}
}

// A login the file cannot hand over is no error: Fetch asks the CLI then.
func TestLoadTokenLeavesLoginToCLI(t *testing.T) {
	t.Setenv("MUSE_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	if got, err := loadToken(); got != "" || err != nil {
		t.Fatalf("no auth.json: got %q, %v; want no token and no error", got, err)
	}
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth"}}}`)
	if got, err := loadToken(); got != "" || err != nil {
		t.Fatalf("login without token: got %q, %v; want no token and no error", got, err)
	}
}

func TestLoadTokenNoMetaLogin(t *testing.T) {
	path := writeAuth(t, `{"providers":{"other":{"mechanism":"api_key"}}}`)
	_, err := loadToken()
	if !usage.IsNotConfigured(err) {
		t.Fatalf("err = %v, want NotConfigured", err)
	}
	if msg := err.Error(); !strings.Contains(msg, "run `muse login`") || !strings.Contains(msg, path) {
		t.Errorf("err = %q, want the login hint with the auth path", msg)
	}
}

func TestLoadTokenCorruptAuth(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"access_token":"dca:secret-tok`)
	_, err := loadToken()
	if err == nil || usage.IsNotConfigured(err) {
		t.Fatalf("err = %v, want a parse error", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %q, must not print the file's contents", err)
	}
}

// mintServer serves one canned mint response, recording the request it saw.
type mintServer struct {
	t        *testing.T
	hits     int
	auth     string
	versions []string
	body     []byte
	status   int
	payload  string
}

func (m *mintServer) handler(w http.ResponseWriter, r *http.Request) {
	m.hits++
	if r.Method != http.MethodPost {
		m.t.Errorf("method = %s, want POST", r.Method)
	}
	m.auth = r.Header.Get("Authorization")
	m.versions = append(m.versions, r.Header.Get("X-Api-Version"))
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		m.t.Errorf("Content-Type = %q, want application/json", ct)
	}
	body, _ := io.ReadAll(r.Body)
	m.body = body
	w.WriteHeader(m.status)
	_, _ = w.Write([]byte(m.payload))
}

func serveMint(t *testing.T, status int, payload string) *mintServer {
	t.Helper()
	m := &mintServer{t: t, status: status, payload: payload}
	srv := httptest.NewServer(http.HandlerFunc(m.handler))
	t.Cleanup(srv.Close)
	old := keyEndpoint
	keyEndpoint = srv.URL
	t.Cleanup(func() { keyEndpoint = old })
	resetMintCache()
	t.Cleanup(resetMintCache)
	return m
}

const mintPayload = `{
	"is_subs_active": true,
	"subs_tier_name": "Muse Code Power Usage",
	"subs_usage": {
		"window": {"used_percent": 10, "window_duration_mins": 300, "resets_at": 1789568145},
		"weekly": {"used_percent": 20, "resets_at": 1789948800}
	}
}`

func TestFetchMintsWithDeviceToken(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth","access_token":"dca:test-token"}}}`)
	m := serveMint(t, http.StatusOK, mintPayload)

	report, err := Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.hits != 1 {
		t.Fatalf("endpoint hits = %d, want 1", m.hits)
	}
	if m.auth != "Bearer dca:test-token" {
		t.Fatalf("Authorization = %q, want the device token", m.auth)
	}
	if len(m.versions) != 1 || m.versions[0] != "1.0.0" {
		t.Fatalf("X-Api-Version = %v, want 1.0.0", m.versions)
	}
	if string(m.body) != "{}" {
		t.Fatalf("body = %q, want {}", m.body)
	}
	if len(report.Windows) != 2 || report.Plan == "" {
		t.Fatalf("report = %+v, want plan and two windows", report)
	}
}

func TestFetchReusesMintWithinTTL(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth","access_token":"dca:test-token"}}}`)
	m := serveMint(t, http.StatusOK, mintPayload)

	if _, err := Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if m.hits != 1 {
		t.Fatalf("endpoint hits = %d, want 1 (cached)", m.hits)
	}
	mintMu.Lock()
	cached := mintCached
	mintMu.Unlock()
	if cached == nil || cached.SubsTierName != "Muse Code Power Usage" {
		t.Fatalf("mintCached = %+v, want parsed mintResponse cached", cached)
	}
}

func TestFetchRejectedLogin(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth","access_token":"LLM|not-a-login"}}}`)
	serveMint(t, http.StatusUnauthorized, `{"error":"bad key","email":"you@example.com"}`)

	_, err := Fetch(context.Background())
	if err == nil {
		t.Fatal("Fetch succeeded, want rejection")
	}
	if !strings.Contains(err.Error(), "muse login") {
		t.Fatalf("err = %q, want a re-login hint", err)
	}
	if strings.Contains(err.Error(), "you@example.com") {
		t.Fatalf("err = %q, must not leak the response body", err)
	}
}

func TestFetchNotConfigured(t *testing.T) {
	writeAuth(t, `{"providers":{}}`)
	stubServe(t, func(context.Context) (*serveConn, error) {
		t.Error("the CLI was asked although auth.json names no login")
		return nil, exec.ErrNotFound
	})
	if _, err := Fetch(context.Background()); !usage.IsNotConfigured(err) {
		t.Fatalf("err = %v, want NotConfigured", err)
	}
}

// An inline token keeps the HTTP path: the CLI is not started.
func TestFetchInlineTokenDoesNotAskCLI(t *testing.T) {
	writeAuth(t, `{"providers":{"meta":{"mechanism":"oauth","access_token":"dca:test-token"}}}`)
	serveMint(t, http.StatusOK, mintPayload)
	stubServe(t, func(context.Context) (*serveConn, error) {
		t.Error("the CLI was asked although the token is inline")
		return nil, exec.ErrNotFound
	})
	if _, err := Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
}
