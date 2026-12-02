package main

import (
	"fmt"
	"testing"
)

func report(t *testing.T, account string, minutes int64, pct float64, resets int64) {
	t.Helper()
	body := fmt.Sprintf(`{"account":%q,"provider":"claude","label":"work1","host":"box","windows":[{"window_minutes":%d,"used_percent":%v,"resets_at":%d}]}`,
		account, minutes, pct, resets)
	if code, m := do(t, "POST", "/usage/report", body); code != 200 {
		t.Fatalf("report: %d %v", code, m)
	}
}

func usageWindows(t *testing.T) map[string]map[float64]map[string]any {
	t.Helper()
	code, m := do(t, "GET", "/usage", "")
	if code != 200 {
		t.Fatalf("usage: %d", code)
	}
	out := map[string]map[float64]map[string]any{}
	for _, a := range m["accounts"].([]any) {
		acc := a.(map[string]any)
		ws := map[float64]map[string]any{}
		for _, w := range acc["windows"].([]any) {
			win := w.(map[string]any)
			ws[win["window_minutes"].(float64)] = win
		}
		out[acc["account"].(string)] = ws
	}
	return out
}

func TestUsageMergeWithinWindowKeepsHighest(t *testing.T) {
	setup(t)
	reset := now() + 3600
	report(t, "claude:a", 300, 40, reset)
	report(t, "claude:a", 300, 25, reset+2) // an idle session re-reporting what it last saw
	report(t, "claude:a", 10080, 12, reset+86400)
	w := usageWindows(t)["claude:a"]
	if w[300]["used_percent"] != 40.0 {
		t.Fatalf("stale lower value overwrote: %v", w[300])
	}
	if w[10080]["used_percent"] != 12.0 || len(w) != 2 {
		t.Fatalf("weekly window missing: %v", w)
	}
}

func TestUsageNewWindowReplacesAndOldIsIgnored(t *testing.T) {
	setup(t)
	old := now() - 60 // already reset
	report(t, "claude:a", 300, 90, old)
	if w := usageWindows(t)["claude:a"][300]; w["expired"] != true {
		t.Fatalf("past reset should read expired: %v", w)
	}
	next := now() + 5*3600
	report(t, "claude:a", 300, 3, next)
	report(t, "claude:a", 300, 95, old) // a late report from the previous window
	w := usageWindows(t)["claude:a"][300]
	if w["used_percent"] != 3.0 || w["resets_at"].(float64) != float64(next) || w["expired"] != false {
		t.Fatalf("new window not kept: %v", w)
	}
}

func TestUsageAccountsAreSeparateAndValidated(t *testing.T) {
	setup(t)
	report(t, "claude:a", 300, 10, now()+100)
	report(t, "codex:b", 10080, 9, now()+100)
	if n := len(usageWindows(t)); n != 2 {
		t.Fatalf("want 2 accounts, got %d", n)
	}
	for _, body := range []string{
		`{"provider":"claude","windows":[{"window_minutes":300,"used_percent":1}]}`,
		`{"account":"x","provider":"claude","windows":[]}`,
		`{"account":"x","provider":"claude","windows":[{"window_minutes":0,"used_percent":1}]}`,
	} {
		if code, _ := do(t, "POST", "/usage/report", body); code != 400 {
			t.Fatalf("want 400 for %s, got %d", body, code)
		}
	}
	report(t, "claude:c", 300, 250, now()+100) // clamped
	if w := usageWindows(t)["claude:c"][300]; w["used_percent"] != 100.0 {
		t.Fatalf("not clamped: %v", w)
	}
}

func TestUsageReaperForgetsSilentAccounts(t *testing.T) {
	setup(t)
	report(t, "claude:a", 300, 10, now()+100)
	reapUsage(now() + usageRetention + 10)
	if n := len(usageWindows(t)); n != 0 {
		t.Fatalf("want 0 accounts after retention, got %d", n)
	}
}
