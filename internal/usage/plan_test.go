package usage

import "testing"

func TestPlanName(t *testing.T) {
	cases := []struct{ provider, plan, want string }{
		{"Claude", "max/default_claude_max_20x", "Max 20x"},
		{"Claude", "pro", "Pro"},
		{"Claude", "pro/default_claude_ai", "Pro"},
		{"Claude", "", ""},
		{"Codex", "plus", "Plus"},
		{"Codex", "prolite", "Pro 100"},
		{"Codex", "pro", "Pro 200"},
		{"Copilot", "individual", "Pro"},
		{"Copilot", "free_educational_quota", "Student"},
		{"Grok", "GrokPro", "SuperGrok"},
		{"Grok", "XPremium", "X Premium"},
		{"Muse", "muse_code_power", "Power Usage"},
		// A name the provider gives itself.
		{"Kiro", "KIRO PRO", "KIRO PRO"},
		// An id without a name stays as it was sent, with no capital added.
		{"Codex", "mystery", "mystery"},
		{"Grok", "plus", "plus"},
		{"Claude", "mystery/default_claude_max_20x", "mystery/default_claude_max_20x"},
		{"Claude", "default_claude_max_20x", "default_claude_max_20x"},
		{"Nobody", "pro", "pro"},
	}
	for _, tc := range cases {
		if got := PlanName(tc.provider, tc.plan); got != tc.want {
			t.Errorf("PlanName(%q, %q) = %q, want %q", tc.provider, tc.plan, got, tc.want)
		}
	}
}
