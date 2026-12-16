package model

import (
	"net/http"
	"strings"
	"testing"
)

// presetRules 取出内置预设里的规则; 找不到即测试自身写错了。
func presetRules(t *testing.T) []QuotaRule {
	t.Helper()
	for _, preset := range QuotaRulePresets() {
		if preset.ID == "agent-router" {
			return preset.Rules
		}
	}
	t.Fatal("agent-router quota preset is missing")
	return nil
}

// TestQuotaPresetMatchesOnlyExhaustedQuota 是预设的验收面:
// 两种额度耗尽的原文都要命中, 而"服务临时不可用"这句任何状态码下都不许命中。
func TestQuotaPresetMatchesOnlyExhaustedQuota(t *testing.T) {
	rules := presetRules(t)

	for _, tc := range []struct {
		name   string
		status int
		body   string
		rule   int // 命中的规则下标; -1 表示不该命中。
	}{
		{
			name:   "budget pool exhausted",
			status: http.StatusPaymentRequired,
			body:   `{"error":{"message":"Budget pool quota has been exhausted, please top up"}}`,
			rule:   0,
		},
		{
			name:   "user quota is not enough",
			status: http.StatusForbidden,
			body:   `{"type":"error","error":{"type":"permission_error","message":"user quota is not enough"}}`,
			rule:   1,
		},
		{
			name:   "case insensitive",
			status: http.StatusPaymentRequired,
			body:   `{"message":"BUDGET POOL QUOTA HAS BEEN EXHAUSTED"}`,
			rule:   0,
		},
		{
			name:   "transient service error under the same status",
			status: http.StatusPaymentRequired,
			body:   `{"error":{"message":"Quota service is temporarily unavailable"}}`,
			rule:   -1,
		},
		{
			name:   "transient service error under 403",
			status: http.StatusForbidden,
			body:   `{"error":{"message":"Quota service is temporarily unavailable"}}`,
			rule:   -1,
		},
		{
			name:   "right text but wrong status",
			status: http.StatusTooManyRequests,
			body:   `{"error":{"message":"Budget pool quota has been exhausted"}}`,
			rule:   -1,
		},
		{
			name:   "unrelated failure",
			status: http.StatusInternalServerError,
			body:   `{"error":{"message":"internal error"}}`,
			rule:   -1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule, matched := MatchQuotaRule(rules, tc.status, tc.body)
			if tc.rule < 0 {
				if matched {
					t.Fatalf("matched rule %+v for %d %q, want no match", rule, tc.status, tc.body)
				}
				return
			}
			if !matched {
				t.Fatalf("no rule matched %d %q", tc.status, tc.body)
			}
			if rule != rules[tc.rule] {
				t.Fatalf("matched %+v, want %+v", rule, rules[tc.rule])
			}
			if rule.Action != QuotaActionDisableKey {
				t.Fatalf("preset action = %q, want %q", rule.Action, QuotaActionDisableKey)
			}
		})
	}
}

// TestQuotaRuleStatusZeroMatchesAnyStatus 验证 status=0 的规则按字面只看正文, 与状态码无关。
func TestQuotaRuleStatusZeroMatchesAnyStatus(t *testing.T) {
	rule := QuotaRule{BodyContains: "insufficient_quota", Action: QuotaActionDisableKey}
	for _, status := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
		if !rule.Match(status, `{"error":{"code":"insufficient_quota"}}`) {
			t.Fatalf("status %d did not match a status-agnostic rule", status)
		}
	}
	if !rule.Match(http.StatusOK, `{"error":{"code":"insufficient_quota"}}`) {
		t.Fatal("body-only rule should ignore the status entirely")
	}
	// 只有状态码、没有正文片段的规则: 任何正文都算命中, body_contains 为空即不设正文条件。
	statusOnly := QuotaRule{Status: http.StatusPaymentRequired, Action: QuotaActionDisableKey}
	if !statusOnly.Match(http.StatusPaymentRequired, "") {
		t.Fatal("status-only rule did not match an empty body")
	}
	if statusOnly.Match(http.StatusForbidden, "") {
		t.Fatal("status-only rule matched a different status")
	}
}

// TestMatchQuotaRuleTakesFirstMatch 规则按用户写的顺序判定: 先写的那条先定。
func TestMatchQuotaRuleTakesFirstMatch(t *testing.T) {
	rules := []QuotaRule{
		{Status: 0, BodyContains: "quota", Action: QuotaActionDisableKey},
		{Status: http.StatusPaymentRequired, BodyContains: "quota", Action: QuotaActionDisableKey},
	}
	rule, matched := MatchQuotaRule(rules, http.StatusPaymentRequired, "quota exhausted")
	if !matched || rule != rules[0] {
		t.Fatalf("matched %+v (matched=%v), want the first rule", rule, matched)
	}
}

// TestNormalizeQuotaRules 校验写入前的规范化: 动作缺省补齐, 空规则与未知动作拒绝。
func TestNormalizeQuotaRules(t *testing.T) {
	rules, err := NormalizeQuotaRules([]QuotaRule{{Status: http.StatusPaymentRequired, BodyContains: "  budget pool quota  "}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].Action != QuotaActionDisableKey || rules[0].BodyContains != "budget pool quota" {
		t.Fatalf("normalized = %+v", rules)
	}

	if _, err := NormalizeQuotaRules([]QuotaRule{{Status: 0, BodyContains: "  "}}); err == nil {
		t.Fatal("a rule with neither status nor body was accepted")
	}
	if _, err := NormalizeQuotaRules([]QuotaRule{{Status: 402, Action: "disable_channel"}}); err == nil {
		t.Fatal("an unsupported action was accepted")
	}
	if _, err := NormalizeQuotaRules([]QuotaRule{{Status: -1, BodyContains: "x"}}); err == nil {
		t.Fatal("a negative status was accepted")
	}
}

// TestQuotaRuleReason 记录的停用原因要能认出是哪条规则, 并带上游原文的短摘录。
func TestQuotaRuleReason(t *testing.T) {
	rule := QuotaRule{Status: http.StatusPaymentRequired, BodyContains: "Budget pool quota has been exhausted", Action: QuotaActionDisableKey}
	reason := rule.Reason(`{"error":  {"message": "Budget pool quota has been exhausted"}}`)
	for _, want := range []string{"402", "Budget pool quota has been exhausted", `{"error": {"message":`} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason %q does not mention %q", reason, want)
		}
	}

	long := rule.Reason(strings.Repeat("x", 1000))
	_, excerpt, found := strings.Cut(long, ": ")
	if !found {
		t.Fatalf("reason %q has no upstream excerpt", long)
	}
	if runes := []rune(excerpt); len(runes) > quotaReasonBodyLimit+1 {
		t.Fatalf("excerpt kept %d runes, want at most %d", len(runes), quotaReasonBodyLimit+1)
	}
	if !strings.HasSuffix(excerpt, "…") {
		t.Fatalf("excerpt %q was not marked as truncated", excerpt)
	}
}