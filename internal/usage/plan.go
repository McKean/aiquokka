package usage

import "strings"

// planNames maps a provider's plan ids to the names its own pages give those
// plans. Each group says where its names were read and when; where an id does
// not read like its name, it also says which of the provider's own programs
// ties the two. An id that no page names stays out of the table and is printed
// as the provider sent it, since a guess would read as the provider's name.
var planNames = map[string]map[string]string{
	"Claude": {
		// https://claude.com/pricing, read 31 Dec 2026.
		"free":       "Free",
		"pro":        "Pro",
		"max":        "Max",
		"team":       "Team",
		"enterprise": "Enterprise",

		// https://support.claude.com/en/articles/17728952, read 31 Dec 2026:
		// Anthropic now calls the 20x size of Max "Ultra". Claude Code 2.1.358
		// still has it as the tier "default_claude_max_20x", so only the whole
		// plan tells it from the other sizes of Max.
		"max/default_claude_max_20x": "Ultra",
	},
	"Codex": {
		// https://chatgpt.com/pricing, read 31 Dec 2026. Every id here is
		// tied to its name by Codex's own client:
		// https://github.com/openai/codex/blob/main/codex-rs/tui/src/subscription.rs
		"free":                            "Free",
		"go":                              "Go",
		"plus":                            "Plus",
		"team":                            "Business",
		"self_serve_business_usage_based": "Business",
		"business":                        "Enterprise",
		"ent26":                           "Enterprise",
		"enterprise":                      "Enterprise",
		"enterprise_cbp_usage_based":      "Enterprise",
		"edu":                             "Edu",

		// https://help.openai.com/en/articles/9793128, read 31 Dec 2026.
		"prolite": "Pro 100",
		"pro":     "Pro 200",
		"promax":  "Pro 500",
	},
	"Copilot": {
		// https://docs.github.com/en/copilot/get-started/plans, read
		// 31 Dec 2026. Ids tied to names by GitHub's own editor:
		// https://github.com/microsoft/vscode/blob/main/src/vs/workbench/services/chat/common/chatEntitlementService.ts
		"free_limited_copilot":   "Free",
		"free_educational_quota": "Student",
		"individual_edu":         "Student",
		"individual":             "Pro",
		"individual_pro":         "Pro+",
		"individual_max":         "Max",
		"business":               "Business",
		"enterprise":             "Enterprise",
	},
	"Grok": {
		// https://docs.grok.com/grok/faq, read 31 Dec 2026. Ids tied to names
		// by Grok's own client:
		// https://github.com/xai-org/grok-build/blob/main/crates/codegen/xai-grok-shell/src/agent/mvp_agent/mod.rs
		"GrokPro":      "SuperGrok",
		"SuperGrokPro": "SuperGrok Heavy",
		"XPremium":     "X Premium",
		"XPremiumPlus": "X Premium+",
	},
	"Muse": {
		// https://dev.meta.ai/products/muse-code, read 31 Dec 2026. The name
		// is the one Meta's key-mint call gives, so that a login read through
		// the CLI, which reports the id, is named the same.
		"muse_code_power": "Power Usage",
	},
}

// PlanName turns the plan a provider reports into the name a person knows it
// by: Codex's "prolite" is "Pro 100" and Claude's "max/default_claude_max_20x"
// is "Ultra". A plan it has no name for is returned as it is.
func PlanName(provider, plan string) string {
	name, ok := planNames[provider][plan]
	if !ok && provider == "Claude" {
		// Claude's plan is "subscription/rate-limit tier", and a tier without
		// an entry of its own leaves the subscription's name.
		subscription, _, _ := strings.Cut(plan, "/")
		name, ok = planNames[provider][subscription]
	}
	if !ok {
		return plan
	}
	return name
}
