package deepseek

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/McKean/aiquokka/internal/httpx/httpxtest"
)

func TestReportFromResponseSingleCurrency(t *testing.T) {
	resp := &balanceResponse{
		IsAvailable: new(true),
		BalanceInfos: []balanceInfo{{
			Currency:        "CNY",
			TotalBalance:    "110.00",
			GrantedBalance:  "10.00",
			ToppedUpBalance: "100.00",
		}},
	}

	report, err := reportFromResponse(resp)
	if err != nil {
		t.Fatalf("reportFromResponse() err = %v", err)
	}

	if report.Provider != "DeepSeek" {
		t.Fatalf("Provider = %q, want DeepSeek", report.Provider)
	}
	if len(report.Windows) != 1 {
		t.Fatalf("Windows = %d, want 1", len(report.Windows))
	}
	w := report.Windows[0]
	if w.Label != "Balance" {
		t.Fatalf("Label = %q, want Balance", w.Label)
	}
	if w.Remaining == nil || *w.Remaining != 110.0 {
		t.Fatalf("Remaining = %v, want 110.0", w.Remaining)
	}
	if w.Currency != "CNY" {
		t.Fatalf("Currency = %q, want CNY", w.Currency)
	}
	if len(report.Extra) != 2 {
		t.Fatalf("Extra = %d, want 2", len(report.Extra))
	}
	if report.Extra[0].Label != "Granted" || report.Extra[0].Value != "¥10.00" {
		t.Fatalf("Extra[0] = %+v, want Granted ¥10.00", report.Extra[0])
	}
	if report.Extra[1].Label != "Topped up" || report.Extra[1].Value != "¥100.00" {
		t.Fatalf("Extra[1] = %+v, want Topped up ¥100.00", report.Extra[1])
	}
}

func TestReportFromResponseUnavailable(t *testing.T) {
	report, err := reportFromResponse(&balanceResponse{IsAvailable: new(false)})
	if err != nil {
		t.Fatalf("reportFromResponse() err = %v", err)
	}
	if len(report.Windows) != 0 {
		t.Fatalf("Windows = %d, want 0", len(report.Windows))
	}
	if len(report.Extra) != 1 || report.Extra[0].Label != "Status" {
		t.Fatalf("Extra = %+v, want Status fact", report.Extra)
	}
}

func TestReportFromResponseMultipleCurrencies(t *testing.T) {
	resp := &balanceResponse{
		IsAvailable: new(true),
		BalanceInfos: []balanceInfo{
			{Currency: "USD", TotalBalance: "5.00", GrantedBalance: "5.00"},
			{Currency: "CNY", TotalBalance: "20.00", ToppedUpBalance: "20.00"},
		},
	}

	report, err := reportFromResponse(resp)
	if err != nil {
		t.Fatalf("reportFromResponse() err = %v", err)
	}

	if len(report.Windows) != 2 {
		t.Fatalf("Windows = %d, want 2", len(report.Windows))
	}
	if report.Windows[0].Label != "Balance (USD)" || report.Windows[1].Label != "Balance (CNY)" {
		t.Fatalf("labels = %q, %q", report.Windows[0].Label, report.Windows[1].Label)
	}
}

func TestParseMoney(t *testing.T) {
	if v, err := parseMoney(" 12.34 "); err != nil || v != 12.34 {
		t.Fatalf("parseMoney = %v, %v", v, err)
	}
	if _, err := parseMoney(""); err == nil {
		t.Fatal("parseMoney(\"\") should error")
	}
}

// The label names the currency only when there are several; the ID always does.
func TestBalanceWindowIDNamesTheCurrency(t *testing.T) {
	single, err := reportFromResponse(&balanceResponse{IsAvailable: new(true), BalanceInfos: []balanceInfo{
		{Currency: "CNY", TotalBalance: "110.00"},
	}})
	if err != nil {
		t.Fatalf("single reportFromResponse() err = %v", err)
	}
	if w := single.Windows[0]; w.ID != "balance/cny" || w.Label != "Balance" {
		t.Fatalf("single currency window = %+v", w)
	}
	multi, err := reportFromResponse(&balanceResponse{IsAvailable: new(true), BalanceInfos: []balanceInfo{
		{Currency: "CNY", TotalBalance: "110.00"},
		{Currency: "USD", TotalBalance: "5.00"},
	}})
	if err != nil {
		t.Fatalf("multi reportFromResponse() err = %v", err)
	}
	if multi.Windows[0].ID != "balance/cny" || multi.Windows[1].ID != "balance/usd" {
		t.Fatalf("multi currency windows = %+v", multi.Windows)
	}
	if id := balanceID(""); id != "balance" {
		t.Fatalf("balanceID without a currency = %q", id)
	}
}

func TestFetchRejectsMalformedEnvelope(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "empty object", body: `{}`},
		{name: "missing is_available with rows", body: `{"balance_infos":[{"currency":"USD","total_balance":"5.00"}]}`},
		{name: "available without balance_infos", body: `{"is_available":true}`},
		{name: "available with empty balance_infos", body: `{"is_available":true,"balance_infos":[]}`},
		{name: "available with unusable row", body: `{"is_available":true,"balance_infos":[{}]}`},
		{name: "available with non-finite total", body: `{"is_available":true,"balance_infos":[{"currency":"USD","total_balance":"NaN"}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("DEEPSEEK_API_KEY", "sk-test")
			t.Setenv("DEEPSEEK_BASE_URL", "")
			httpxtest.Stub(t, func(*http.Request) (int, string) {
				return http.StatusOK, tc.body
			})

			if report, err := Fetch(context.Background()); err == nil {
				t.Fatalf("Fetch(%s) succeeded with %+v, want error", tc.body, report)
			}
		})
	}
}

func TestFetchPreservesUnavailableAndMixedRows(t *testing.T) {
	t.Run("unavailable", func(t *testing.T) {
		t.Setenv("DEEPSEEK_API_KEY", "sk-test")
		t.Setenv("DEEPSEEK_BASE_URL", "")
		httpxtest.Stub(t, func(*http.Request) (int, string) {
			return http.StatusOK, `{"is_available":false}`
		})

		report, err := Fetch(context.Background())
		if err != nil {
			t.Fatalf("Fetch() err = %v", err)
		}
		if len(report.Windows) != 0 {
			t.Fatalf("Windows = %+v, want 0", report.Windows)
		}
		if len(report.Extra) != 1 || report.Extra[0].Label != "Status" || report.Extra[0].Value != "unavailable" {
			t.Fatalf("Extra = %+v, want Status: unavailable", report.Extra)
		}
	})

	t.Run("mixed valid and unusable rows", func(t *testing.T) {
		t.Setenv("DEEPSEEK_API_KEY", "sk-test")
		t.Setenv("DEEPSEEK_BASE_URL", "")
		httpxtest.Stub(t, func(*http.Request) (int, string) {
			return http.StatusOK, `{"is_available":true,"balance_infos":[{},{"currency":"USD","total_balance":"5.00","granted_balance":"2.00"}]}`
		})

		report, err := Fetch(context.Background())
		if err != nil {
			t.Fatalf("Fetch() err = %v", err)
		}
		if len(report.Windows) != 1 {
			t.Fatalf("Windows = %+v, want 1", report.Windows)
		}
		w := report.Windows[0]
		if w.ID != "balance/usd" || w.Remaining == nil || *w.Remaining != 5.0 || w.Currency != "USD" {
			t.Fatalf("Window = %+v, want USD 5.00", w)
		}
	})
}

func TestFetchRejectsNonHTTPSBaseURL(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "sk-test")
	t.Setenv("DEEPSEEK_BASE_URL", "http://evil.example.com")
	httpxtest.Refuse(t)

	if _, err := Fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v, want https enforcement error", err)
	}
}
