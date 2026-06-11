// Copyright (C) 2025 Dashi Project
// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

//go:embed dashboard.html
var dashboardHTML string

var dashboardTmpl = template.Must(
	template.New("base").Funcs(template.FuncMap{
		// truncate returns the first `prefix` chars + "…" + last 4 chars when s is long.
		"truncate": func(s string, prefix int) string {
			if len(s) <= prefix+4 {
				return s
			}
			return s[:prefix] + "…" + s[len(s)-4:]
		},
		// statusBadge returns Tailwind badge classes for a transaction status.
		"statusBadge": func(status string) string {
			base := "inline-flex px-2 py-0.5 rounded-full text-xs font-medium border "
			switch status {
			case "completed":
				return base + "bg-emerald-900/50 text-emerald-300 border-emerald-700/50"
			case "failed":
				return base + "bg-red-900/50 text-red-300 border-red-700/50"
			case "submitted":
				return base + "bg-yellow-900/50 text-yellow-300 border-yellow-700/50"
			case "reserved":
				return base + "bg-amber-900/50 text-amber-300 border-amber-700/50"
			default:
				return base + "bg-gray-800 text-gray-400 border-gray-700"
			}
		},
	}).Parse(dashboardHTML),
)

// ── Session ───────────────────────────────────────────────────────────────────

const sessionCookieName = "dashi_session"
const sessionMaxAge = 24 * 60 * 60 // 24 h

func signSession(secret string) string {
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	msg := "admin|" + ts
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(msg))
	return base64.StdEncoding.EncodeToString([]byte(msg + "|" + hex.EncodeToString(mac.Sum(nil))))
}

func verifySession(cookieVal, secret string) bool {
	raw, err := base64.StdEncoding.DecodeString(cookieVal)
	if err != nil {
		return false
	}
	parts := strings.SplitN(string(raw), "|", 3)
	if len(parts) != 3 || parts[0] != "admin" {
		return false
	}
	ts, sig := parts[1], parts[2]
	t, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || time.Now().Unix()-t > sessionMaxAge {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("admin|" + ts))
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(sig), []byte(expected))
}

// DashboardAuthMiddleware redirects to /dashboard/login when no valid session exists.
func DashboardAuthMiddleware(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		cookie, err := c.Cookie(sessionCookieName)
		if err != nil || !verifySession(cookie, secret) {
			c.Redirect(http.StatusFound, "/dashboard/login")
			c.Abort()
			return
		}
		c.Next()
	}
}

// ── View types ────────────────────────────────────────────────────────────────

type ServiceStatus struct {
	Name    string
	Healthy bool
	Detail  string
}

type RateLimitInfo struct {
	GlobalWindows int64
	KeyWindows    int64
	SenderWindows int64
}

// SpendingView contains pre-formatted strings for the spending analytics cards.
type SpendingView struct {
	TotalSpent string // SUI, 4 dp, or "—"
	AvgGas     string // SUI, 6 dp, or "—"
	DailyBurn  string // SUI, 4 dp, or "—"
	Runway     string // "~N days", "∞", or "—"
}

type DashboardData struct {
	// Shared
	Network string
	Version string

	// Login-only
	LoginError string

	// Dashboard-only
	Balance        string
	BalanceLow     bool
	SponsorAddress string
	Stats          DashboardStats
	Spending       SpendingView
	TopSenders     []TopSender
	Services       []ServiceStatus
	DailyLabels    template.JS
	DailyCounts    template.JS
	DailyErrors    template.JS
	RecentTxns     []TxnRow
	RateLimitInfo  RateLimitInfo
	GeneratedAt    string
}

// ── Service health ────────────────────────────────────────────────────────────

func (h *Handlers) checkServices(ctx context.Context) []ServiceStatus {
	out := []ServiceStatus{
		{Name: "API Server", Healthy: true, Detail: "ok"},
	}

	// PostgreSQL
	dbErr := h.db.conn.PingContext(ctx)
	out = append(out, ServiceStatus{Name: "PostgreSQL", Healthy: dbErr == nil, Detail: errDetail(dbErr)})

	// Redis
	var redisErr error
	if h.rl != nil {
		redisErr = h.rl.rdb.Ping(ctx).Err()
	} else {
		redisErr = fmt.Errorf("not connected")
	}
	out = append(out, ServiceStatus{Name: "Redis", Healthy: redisErr == nil, Detail: errDetail(redisErr)})

	// sui-gas-pool: any HTTP response counts as healthy
	gCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(gCtx, http.MethodGet, h.cfg.GasPoolURL+"/", nil)
	resp, err := http.DefaultClient.Do(req)
	if resp != nil {
		resp.Body.Close()
	}
	gasOK := err == nil || (resp != nil)
	out = append(out, ServiceStatus{Name: "sui-gas-pool", Healthy: gasOK, Detail: errDetail(err)})

	return out
}

func errDetail(err error) string {
	if err == nil {
		return "ok"
	}
	return err.Error()
}

// ── Rate limit info ───────────────────────────────────────────────────────────

func (h *Handlers) rateLimitInfo(ctx context.Context) RateLimitInfo {
	if h.rl == nil {
		return RateLimitInfo{}
	}
	scan := func(pattern string) int64 {
		var n int64
		var cursor uint64
		for {
			keys, next, err := h.rl.rdb.Scan(ctx, cursor, pattern, 100).Result()
			if err != nil {
				break
			}
			n += int64(len(keys))
			cursor = next
			if cursor == 0 {
				break
			}
		}
		return n
	}
	return RateLimitInfo{
		GlobalWindows: scan("rl:global:*"),
		KeyWindows:    scan("rl:key:*"),
		SenderWindows: scan("rl:sender:*"),
	}
}

// ── Handlers ──────────────────────────────────────────────────────────────────

func renderDashboard(c *gin.Context, name string, status int, data DashboardData) {
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(status)
	if err := dashboardTmpl.ExecuteTemplate(c.Writer, name, data); err != nil {
		slog.Error("dashboard template error", "tmpl", name, "err", err)
	}
}

func (h *Handlers) ShowLogin(c *gin.Context) {
	renderDashboard(c, "login", http.StatusOK, DashboardData{Network: h.cfg.Network, Version: version})
}

func (h *Handlers) ProcessLogin(c *gin.Context) {
	if c.PostForm("password") != h.cfg.DashboardPassword {
		slog.Warn("dashboard: failed login attempt", "ip", c.ClientIP())
		renderDashboard(c, "login", http.StatusUnauthorized, DashboardData{
			Network:    h.cfg.Network,
			Version:    version,
			LoginError: "Invalid password.",
		})
		return
	}
	slog.Info("dashboard: login", "ip", c.ClientIP())
	c.SetCookie(sessionCookieName, signSession(h.cfg.SessionSecret), sessionMaxAge, "/dashboard", "", false, true)
	c.Redirect(http.StatusFound, "/dashboard")
}

func (h *Handlers) Logout(c *gin.Context) {
	c.SetCookie(sessionCookieName, "", -1, "/dashboard", "", false, true)
	c.Redirect(http.StatusFound, "/dashboard/login")
}

// buildSpendingView formats raw MIST aggregates into display strings.
// balanceSUI is the live wallet balance used to calculate the runway.
func buildSpendingView(s SpendingStats, balanceSUI float64) SpendingView {
	const mist = 1_000_000_000.0
	if s.CompletedCount == 0 {
		return SpendingView{TotalSpent: "—", AvgGas: "—", DailyBurn: "—", Runway: "—"}
	}
	dailySUI := float64(s.WeeklyFeeMist) / 7.0 / mist
	runway := "∞"
	if dailySUI > 0 {
		runway = fmt.Sprintf("~%d days", int(balanceSUI/dailySUI))
	}
	return SpendingView{
		TotalSpent: fmt.Sprintf("%.4f", float64(s.TotalFeeMist)/mist),
		AvgGas:     fmt.Sprintf("%.6f", float64(s.TotalFeeMist)/float64(s.CompletedCount)/mist),
		DailyBurn:  fmt.Sprintf("%.4f", dailySUI),
		Runway:     runway,
	}
}

func (h *Handlers) ShowDashboard(c *gin.Context) {
	ctx := c.Request.Context()

	balance, _ := h.sui.GetBalance(ctx)
	balanceVal, _ := strconv.ParseFloat(balance, 64)
	balanceLow := h.cfg.BalanceWarnThreshold > 0 && balanceVal < h.cfg.BalanceWarnThreshold

	stats, err := h.db.GetDashboardStats(ctx)
	if err != nil {
		slog.Warn("dashboard: stats query failed", "err", err)
	}

	daily, err := h.db.GetDailyStats(ctx, 7)
	if err != nil {
		slog.Warn("dashboard: daily stats failed", "err", err)
	}
	daily = fillMissingDays(daily, 7)

	labels := make([]string, len(daily))
	counts := make([]int, len(daily))
	errs := make([]int, len(daily))
	for i, d := range daily {
		labels[i] = d.Date[5:] // MM-DD
		counts[i] = d.Total
		errs[i] = d.Errors
	}
	labelsJSON, _ := json.Marshal(labels)
	countsJSON, _ := json.Marshal(counts)
	errsJSON, _ := json.Marshal(errs)

	txns, _ := h.db.GetRecentTransactions(ctx, 20)

	spendRaw, err := h.db.GetSpendingStats(ctx)
	if err != nil {
		slog.Warn("dashboard: spending stats failed", "err", err)
	}

	topSenders, err := h.db.GetTopSenders(ctx, 10)
	if err != nil {
		slog.Warn("dashboard: top senders failed", "err", err)
	}

	renderDashboard(c, "dashboard", http.StatusOK, DashboardData{
		Network:        h.cfg.Network,
		Version:        version,
		Balance:        balance,
		BalanceLow:     balanceLow,
		SponsorAddress: h.cfg.SponsorAddress,
		Stats:          stats,
		Spending:       buildSpendingView(spendRaw, balanceVal),
		TopSenders:     topSenders,
		Services:       h.checkServices(ctx),
		DailyLabels:    template.JS(labelsJSON),
		DailyCounts:    template.JS(countsJSON),
		DailyErrors:    template.JS(errsJSON),
		RecentTxns:     txns,
		RateLimitInfo:  h.rateLimitInfo(ctx),
		GeneratedAt:    time.Now().UTC().Format("2006-01-02 15:04:05 UTC"),
	})
}

// fillMissingDays ensures the slice always covers exactly n days, oldest first.
func fillMissingDays(stats []DailyStat, n int) []DailyStat {
	have := make(map[string]DailyStat, len(stats))
	for _, s := range stats {
		have[s.Date] = s
	}
	out := make([]DailyStat, n)
	for i := range n {
		day := time.Now().UTC().AddDate(0, 0, -(n-1-i)).Format("2006-01-02")
		if s, ok := have[day]; ok {
			out[i] = s
		} else {
			out[i] = DailyStat{Date: day}
		}
	}
	return out
}
