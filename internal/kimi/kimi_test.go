package kimi

import (
	"context"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/McKean/aiquokka/internal/httpx/httpxtest"
)

func TestToWindowSetsPercentageAndKeepsCounts(t *testing.T) {
	w := toWindow("Weekly", row{
		Used:  num{set: true, v: 78},
		Limit: num{set: true, v: 100},
	})
	if w == nil {
		t.Fatal("toWindow() returned nil")
	}
	if w.Used == nil || *w.Used != 78 || w.Limit == nil || *w.Limit != 100 {
		t.Fatalf("absolute counts not preserved: %#v", w)
	}
	if w.UsedPercent == nil || math.Abs(*w.UsedPercent-78) > 0.000001 {
		t.Fatalf("UsedPercent = %v, want 78", w.UsedPercent)
	}
}

func TestToWindowDerivesPercentageFromRemaining(t *testing.T) {
	w := toWindow("5h", row{
		Limit:     num{set: true, v: 100},
		Remaining: num{set: true, v: 85},
	})
	if w == nil || w.Used == nil || *w.Used != 15 {
		t.Fatalf("derived usage = %#v, want 15", w)
	}
	if w.UsedPercent == nil || math.Abs(*w.UsedPercent-15) > 0.000001 {
		t.Fatalf("UsedPercent = %v, want 15", w.UsedPercent)
	}
}

func TestFetchMalformedUsageUsedOmitsResponseValue(t *testing.T) {
	storeLogin(t, `{"access_token":"tok"}`)
	const marker = "KIMI_SECRET_MARKER_900K"
	huge := marker + strings.Repeat("a", 900_000)
	httpxtest.Stub(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{"usage":{"used":"` + huge + `","limit":"100"}}`
	})

	_, err := Fetch(context.Background())
	if err == nil {
		t.Fatal("Fetch succeeded on malformed usage.used, want decode error")
	}
	if len(err.Error()) > 256 {
		t.Fatalf("Fetch error not bounded: len=%d", len(err.Error()))
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "aaaaaa") {
		t.Fatalf("Fetch error leaked malformed usage.used value: %q", err.Error())
	}
}

func TestWindowDurationHandlesUnitsAndRejectsUnknown(t *testing.T) {
	cases := []struct {
		w    window
		want time.Duration
	}{
		{window{Duration: 30, TimeUnit: "SECOND"}, 30 * time.Second},
		{window{Duration: 300, TimeUnit: "TIME_UNIT_MINUTE"}, 5 * time.Hour},
		{window{Duration: 5, TimeUnit: "HOUR"}, 5 * time.Hour},
		{window{Duration: 1, TimeUnit: "DAY"}, 24 * time.Hour},
		{window{Duration: 1, TimeUnit: "WEEK"}, 7 * 24 * time.Hour},
		{window{Duration: 10, TimeUnit: ""}, 0},
		{window{Duration: 10, TimeUnit: "TIME_UNIT_UNKNOWN"}, 0},
		{window{Duration: -5, TimeUnit: "MINUTE"}, 0},
	}
	for _, tc := range cases {
		if got := windowDuration(tc.w); got != tc.want {
			t.Errorf("windowDuration(%+v) = %v, want %v", tc.w, got, tc.want)
		}
	}
	if lbl := windowLabel(row{}, window{Duration: 10, TimeUnit: "UNKNOWN"}); lbl != "window" {
		t.Errorf("windowLabel unknown unit = %q, want window", lbl)
	}
}

func TestToWindowClampsPercentAndFetchRejectsEmptyEnvelope(t *testing.T) {
	// remaining > limit clamps to 0; used > limit clamps to 100.
	wLow := toWindow("5h", row{Limit: num{set: true, v: 100}, Remaining: num{set: true, v: 150}})
	if wLow == nil || *wLow.UsedPercent != 0 {
		t.Fatalf("remaining > limit = %+v, want 0%%", wLow)
	}
	wHigh := toWindow("5h", row{Used: num{set: true, v: 150}, Limit: num{set: true, v: 100}})
	if wHigh == nil || *wHigh.UsedPercent != 100 {
		t.Fatalf("used > limit = %+v, want 100%%", wHigh)
	}

	var n num
	if err := n.UnmarshalJSON([]byte(`"NaN"`)); err == nil {
		t.Fatal("UnmarshalJSON(NaN) succeeded, want error")
	}

	storeLogin(t, `{"access_token":"tok"}`)
	httpxtest.Stub(t, func(*http.Request) (int, string) {
		return http.StatusOK, `{}`
	})
	if _, err := Fetch(context.Background()); err == nil {
		t.Fatal("Fetch succeeded on empty envelope, want error")
	}
}
