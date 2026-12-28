package deepseek

import (
	"context"
	"strings"
	"testing"

	"github.com/McKean/aiquokka/internal/httpx/httpxtest"
)

func TestReportFromResponseSingleCurrency(t *testing.T) {
	resp := &balanceResponse{
		IsAvailable: true,
		BalanceInfos: []balanceInfo{{
			Currency:        "CNY",
			TotalBalance:    "110.00",
			GrantedBalance:  "10.00",
			ToppedUpBalance: "100.00",
		}},
	}

	report := reportFromResponse(resp)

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
	report := reportFromResponse(&balanceResponse{IsAvailable: false})
	if len(report.Windows) != 0 {
		t.Fatalf("Windows = %d, want 0", len(report.Windows))
	}
	if len(report.Extra) != 1 || report.Extra[0].Label != "Status" {
		t.Fatalf("Extra = %+v, want Status fact", report.Extra)
	}
}

func TestReportFromResponseMultipleCurrencies(t *testing.T) {
	resp := &balanceResponse{
		IsAvailable: true,
		BalanceInfos: []balanceInfo{
			{Currency: "USD", TotalBalance: "5.00", GrantedBalance: "5.00"},
			{Currency: "CNY", TotalBalance: "20.00", ToppedUpBalance: "20.00"},
		},
	}

	report := reportFromResponse(resp)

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
	single := reportFromResponse(&balanceResponse{IsAvailable: true, BalanceInfos: []balanceInfo{
		{Currency: "CNY", TotalBalance: "110.00"},
	}})
	if w := single.Windows[0]; w.ID != "balance/cny" || w.Label != "Balance" {
		t.Fatalf("single currency window = %+v", w)
	}
	multi := reportFromResponse(&balanceResponse{IsAvailable: true, BalanceInfos: []balanceInfo{
		{Currency: "CNY", TotalBalance: "110.00"},
		{Currency: "USD", TotalBalance: "5.00"},
	}})
	if multi.Windows[0].ID != "balance/cny" || multi.Windows[1].ID != "balance/usd" {
		t.Fatalf("multi currency windows = %+v", multi.Windows)
	}
	if id := balanceID(""); id != "balance" {
		t.Fatalf("balanceID without a currency = %q", id)
	}
}

func TestFetchRejectsNonHTTPSBaseURL(t *testing.T) {
	t.Setenv("DEEPSEEK_API_KEY", "sk-test")
	t.Setenv("DEEPSEEK_BASE_URL", "http://evil.example.com")
	httpxtest.Refuse(t)

	if _, err := Fetch(context.Background()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("err = %v, want https enforcement error", err)
	}
}
