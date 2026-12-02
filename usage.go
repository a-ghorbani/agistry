// Usage limits: how much of each subscription account's rate-limit windows (Claude's
// 5-hour and weekly windows, Codex's primary/secondary windows) is used, so the
// dashboard can show it next to the agents spending it.
//
// The server never logs in anywhere. Clients report what their agent already knows:
// Claude Code hands its status line the limits it read from its last API response, and
// Codex writes them into its session logs. Many sessions share one account, and an idle
// session can keep re-reporting what it last saw, so reports are merged per window
// rather than last-writer-wins: within one window (same reset time) usage only grows,
// so the higher value wins; a later reset time means a new window and replaces it; an
// earlier one is a stale report and is ignored. Report order then does not matter.
package main

import (
	"math"
	"net/http"
	"sort"
)

const (
	maxUsageWindows   = 8
	usageRetention    = 30 * 86400 // an account not reported for this long is forgotten
	usageResetSlack   = 300        // reset times within this many seconds are one window
	maxUsageFieldLen  = 128
	maxUsageWindowMin = 60 * 24 * 62 // longer than any real window: rejects garbage
)

func initUsageSchema() error {
	_, err := db.Exec(`
CREATE TABLE IF NOT EXISTS usage_limits (
  account        TEXT NOT NULL,              -- opaque, stable per account (e.g. claude:<uuid>)
  window_minutes INTEGER NOT NULL,
  provider       TEXT NOT NULL DEFAULT '',   -- claude | codex | ...
  label          TEXT NOT NULL DEFAULT '',   -- how to show the account (e.g. the profile)
  plan           TEXT NOT NULL DEFAULT '',
  host           TEXT NOT NULL DEFAULT '',   -- the host of the latest accepted report
  used_percent   REAL NOT NULL DEFAULT 0,
  resets_at      INTEGER NOT NULL DEFAULT 0, -- unix seconds; 0 = unknown
  observed_at    INTEGER NOT NULL DEFAULT 0, -- when this value was last confirmed
  PRIMARY KEY (account, window_minutes)
);`)
	return err
}

type usageWindowIn struct {
	WindowMinutes int64   `json:"window_minutes"`
	UsedPercent   float64 `json:"used_percent"`
	ResetsAt      int64   `json:"resets_at"`
}

// POST /usage/report {account, provider, label, plan, host, observed_at?, windows:[{window_minutes, used_percent, resets_at}]}
func handleUsageReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var in struct {
		Account    string          `json:"account"`
		Provider   string          `json:"provider"`
		Label      string          `json:"label"`
		Plan       string          `json:"plan"`
		Host       string          `json:"host"`
		ObservedAt int64           `json:"observed_at"`
		Windows    []usageWindowIn `json:"windows"`
	}
	if err := readJSON(w, r, &in); err != nil {
		bad(w, "invalid json")
		return
	}
	if in.Account == "" || in.Provider == "" {
		bad(w, "account and provider required")
		return
	}
	for _, s := range []string{in.Account, in.Provider, in.Label, in.Plan, in.Host} {
		if len(s) > maxUsageFieldLen {
			bad(w, "fields must be at most 128 bytes")
			return
		}
	}
	if len(in.Windows) == 0 || len(in.Windows) > maxUsageWindows {
		bad(w, "windows must hold 1 to 8 entries")
		return
	}
	t := now()
	obs := in.ObservedAt
	if obs <= 0 || obs > t {
		obs = t // a client clock ahead of ours must not pin a value as fresh
	}
	accepted := 0
	for _, win := range in.Windows {
		if win.WindowMinutes <= 0 || win.WindowMinutes > maxUsageWindowMin ||
			math.IsNaN(win.UsedPercent) || math.IsInf(win.UsedPercent, 0) {
			bad(w, "each window needs window_minutes and a numeric used_percent")
			return
		}
		pct := math.Max(0, math.Min(100, win.UsedPercent))
		res, err := db.Exec(`
INSERT INTO usage_limits(account, window_minutes, provider, label, plan, host, used_percent, resets_at, observed_at)
VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(account, window_minutes) DO UPDATE SET
  used_percent = CASE WHEN excluded.resets_at > usage_limits.resets_at + ?10 THEN excluded.used_percent
                      ELSE MAX(usage_limits.used_percent, excluded.used_percent) END,
  resets_at    = MAX(usage_limits.resets_at, excluded.resets_at),
  observed_at  = MAX(usage_limits.observed_at, excluded.observed_at),
  provider = excluded.provider, host = excluded.host,
  label = CASE WHEN excluded.label <> '' THEN excluded.label ELSE usage_limits.label END,
  plan  = CASE WHEN excluded.plan  <> '' THEN excluded.plan  ELSE usage_limits.plan  END
WHERE excluded.resets_at >= usage_limits.resets_at - ?10`,
			in.Account, win.WindowMinutes, in.Provider, in.Label, in.Plan, in.Host, pct, win.ResetsAt, obs, usageResetSlack)
		if err != nil {
			fail(w, err)
			return
		}
		if n, _ := res.RowsAffected(); n > 0 {
			accepted++
		}
	}
	ok(w, map[string]any{"status": "ok", "accepted": accepted})
}

type usageWindow struct {
	WindowMinutes int64   `json:"window_minutes"`
	UsedPercent   float64 `json:"used_percent"`
	ResetsAt      int64   `json:"resets_at"`
	ObservedAt    int64   `json:"observed_at"`
	Expired       bool    `json:"expired"` // the window has reset since it was observed
}

type usageAccount struct {
	Account    string        `json:"account"`
	Provider   string        `json:"provider"`
	Label      string        `json:"label"`
	Plan       string        `json:"plan"`
	Host       string        `json:"host"`
	ObservedAt int64         `json:"observed_at"`
	Windows    []usageWindow `json:"windows"`
}

// GET /usage -> {accounts:[{account, provider, label, plan, host, observed_at, windows:[...]}], now}
func handleUsage(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(`
SELECT account, window_minutes, provider, label, plan, host, used_percent, resets_at, observed_at
FROM usage_limits ORDER BY provider, label, account, window_minutes`)
	if err != nil {
		fail(w, err)
		return
	}
	defer rows.Close()
	t := now()
	byAcct := map[string]*usageAccount{}
	out := []*usageAccount{}
	for rows.Next() {
		var a usageAccount
		var win usageWindow
		if err := rows.Scan(&a.Account, &win.WindowMinutes, &a.Provider, &a.Label, &a.Plan, &a.Host,
			&win.UsedPercent, &win.ResetsAt, &win.ObservedAt); err != nil {
			fail(w, err)
			return
		}
		win.Expired = win.ResetsAt > 0 && win.ResetsAt <= t
		acc := byAcct[a.Account]
		if acc == nil {
			a.Windows = []usageWindow{}
			acc = &a
			byAcct[a.Account] = acc
			out = append(out, acc)
		}
		if win.ObservedAt >= acc.ObservedAt { // the freshest window speaks for the account
			acc.ObservedAt, acc.Host = win.ObservedAt, a.Host
			if a.Label != "" {
				acc.Label = a.Label
			}
			if a.Plan != "" {
				acc.Plan = a.Plan
			}
		}
		acc.Windows = append(acc.Windows, win)
	}
	if err := rows.Err(); err != nil {
		fail(w, err)
		return
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Label < out[j].Label
	})
	ok(w, map[string]any{"accounts": out, "now": t})
}

// reapUsage forgets accounts nobody has reported for usageRetention.
func reapUsage(t int64) {
	_, _ = db.Exec(`DELETE FROM usage_limits WHERE observed_at < ?`, t-usageRetention)
}
