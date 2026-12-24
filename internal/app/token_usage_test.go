package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestTokenUsagePermissionsAndParsing(t *testing.T) {
	mockSub2API := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/usage" {
			http.NotFound(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch auth {
		case "Bearer key-main":
			_, _ = w.Write([]byte(`{
				"isValid": true,
				"status": "active",
				"mode": "quota_limited",
				"quota": {"limit": 100, "used": 25.5, "remaining": 74.5, "unit": "USD"},
				"usage": {
					"average_duration_ms": 1500,
					"rpm": 2.4,
					"tpm": 12000,
					"today": {"requests": 10, "input_tokens": 5000, "output_tokens": 2000, "cache_read_tokens": 1000, "total_tokens": 8000, "cost": 1.2, "actual_cost": 1.1},
					"total": {"requests": 200, "input_tokens": 100000, "output_tokens": 50000, "cache_read_tokens": 20000, "total_tokens": 170000, "cost": 26, "actual_cost": 25.5}
				},
				"model_stats": [
					{"model": "gpt-5", "requests": 50, "total_tokens": 50000, "actual_cost": 5.5},
					{"model": "claude-opus", "requests": 150, "total_tokens": 120000, "actual_cost": 20.0}
				],
				"daily_usage": [
					{"date": "2026-12-20", "requests": 40, "total_tokens": 30000, "actual_cost": 4.2},
					{"date": "2026-12-21", "requests": 10, "total_tokens": 8000, "actual_cost": 1.1}
				]
			}`))
		case "Bearer key-yybb":
			_, _ = w.Write([]byte(`{
				"isValid": true,
				"mode": "unrestricted",
				"planName": "订阅分组-test",
				"remaining": 24.5,
				"unit": "USD",
				"subscription": {
					"weekly_limit_usd": 25,
					"weekly_usage_usd": 0.5,
					"weekly_window_start": "2026-12-20T02:00:00+08:00",
					"monthly_limit_usd": 100,
					"monthly_usage_usd": 1.2,
					"expires_at": "2027-01-18T02:00:00+08:00"
				},
				"usage": {
					"today": {"requests": 3, "total_tokens": 3000, "actual_cost": 0.4},
					"total": {"requests": 30, "total_tokens": 30000, "actual_cost": 10.0}
				},
				"model_stats": [],
				"daily_usage": []
			}`))
		default:
			http.Error(w, "unauthorized", http.StatusUnauthorized)
		}
	}))
	defer mockSub2API.Close()

	handler, root := newTestServerWithAuth(t, "admin-pass")

	openclawCfg := map[string]any{
		"models": map[string]any{
			"providers": map[string]any{
				"sub2-yybb": map[string]string{
					"baseUrl": mockSub2API.URL + "/v1",
					"apiKey":  "key-yybb",
				},
				"sub2api": map[string]string{
					"baseUrl": mockSub2API.URL + "/v1",
					"apiKey":  "key-main",
				},
			},
		},
	}
	rawCfg, err := json.Marshal(openclawCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "openclaw.json"), rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}

	adminCookies := loginTestUser(t, handler, "admin", "admin-pass")

	// Admin lists all providers with sub2api sorted first.
	res := doJSONRequest(t, handler, http.MethodGet, "/api/admin/token-providers", nil, adminCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("admin token-providers status=%d body=%s", res.Code, res.Body.String())
	}
	var providersResp struct {
		Providers []string `json:"providers"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &providersResp); err != nil {
		t.Fatal(err)
	}
	if len(providersResp.Providers) != 2 || providersResp.Providers[0] != "sub2api" || providersResp.Providers[1] != "sub2-yybb" {
		t.Fatalf("unexpected providers order: %#v", providersResp.Providers)
	}

	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage?overview=1", nil, adminCookies)
	var overview struct {
		TodayByProvider map[string]tokenUsageTotals `json:"todayByProvider"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &overview); err != nil {
		t.Fatal(err)
	}
	today := overview.TodayByProvider
	if len(today) != 2 || today["sub2api"].TotalTokens != 8000 || today["sub2-yybb"].Requests != 3 {
		t.Fatalf("unexpected overview: %+v", today)
	}

	// Admin queries default provider (sub2api) and verifies sorting of modelStats & dailyUsage.
	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage", nil, adminCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("admin token-usage status=%d body=%s", res.Code, res.Body.String())
	}
	var usage tokenUsageResponse
	if err := json.Unmarshal(res.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if usage.Provider != "sub2api" || !usage.IsValid || usage.Quota == nil || usage.Quota.Remaining != 74.5 {
		t.Fatalf("unexpected usage payload: %+v", usage)
	}
	if len(usage.ModelStats) != 2 || usage.ModelStats[0].Model != "claude-opus" {
		t.Fatalf("expected modelStats sorted by cost desc, got %+v", usage.ModelStats)
	}
	if len(usage.DailyUsage) != 2 || usage.DailyUsage[0].Date != "2026-12-21" {
		t.Fatalf("expected dailyUsage sorted by date desc, got %+v", usage.DailyUsage)
	}

	// Create regular user with access only to sub2-yybb.
	res = doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{
		"username":       "yybb",
		"password":       "yybb-pass",
		"role":           "user",
		"rootPath":       "yybb",
		"tokenProviders": []string{"sub2-yybb"},
	}, adminCookies)
	if res.Code != http.StatusCreated {
		t.Fatalf("create yybb status=%d body=%s", res.Code, res.Body.String())
	}

	// Create regular user with NO token providers.
	res = doJSONRequest(t, handler, http.MethodPost, "/api/admin/users", map[string]any{
		"username": "guest",
		"password": "guest-pass",
		"role":     "user",
		"rootPath": "guest",
	}, adminCookies)
	if res.Code != http.StatusCreated {
		t.Fatalf("create guest status=%d body=%s", res.Code, res.Body.String())
	}

	yybbCookies := loginTestUser(t, handler, "yybb", "yybb-pass")

	// Session reports tokenUsageEnabled=true for yybb.
	res = doJSONRequest(t, handler, http.MethodGet, "/api/session", nil, yybbCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("yybb session status=%d", res.Code)
	}
	var sess map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &sess); err != nil {
		t.Fatal(err)
	}
	if enabled, _ := sess["tokenUsageEnabled"].(bool); !enabled {
		t.Fatalf("expected tokenUsageEnabled=true for yybb, got %#v", sess)
	}

	// Admin sets custom aliases.
	res = doJSONRequest(t, handler, http.MethodPut, "/api/admin/token-providers/aliases", map[string]any{
		"aliases": map[string]string{
			"sub2-yybb": "YYBB 专属订阅",
		},
	}, adminCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("save aliases status=%d body=%s", res.Code, res.Body.String())
	}

	// A single authorized account keeps its detail view.
	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage?overview=1", nil, yybbCookies)
	var single tokenUsageResponse
	if err := json.Unmarshal(res.Body.Bytes(), &single); err != nil {
		t.Fatal(err)
	}
	if len(single.Providers) != 1 || single.Provider != "sub2-yybb" {
		t.Fatalf("unexpected single account overview: %+v", single)
	}

	// yybb can query assigned provider sub2-yybb and receives its alias.
	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage?provider=sub2-yybb", nil, yybbCookies)
	if res.Code != http.StatusOK {
		t.Fatalf("yybb token-usage status=%d body=%s", res.Code, res.Body.String())
	}
	var yybbUsage tokenUsageResponse
	if err := json.Unmarshal(res.Body.Bytes(), &yybbUsage); err != nil {
		t.Fatal(err)
	}
	if yybbUsage.Provider != "sub2-yybb" || yybbUsage.ProviderLabel != "YYBB 专属订阅" || yybbUsage.Status != "active" || yybbUsage.Subscription == nil || yybbUsage.Subscription.WeeklyResetAt == "" || yybbUsage.Subscription.ExpiresAt == "" {
		t.Fatalf("unexpected yybb subscription usage: %+v", yybbUsage)
	}

	// yybb is forbidden from querying unassigned provider sub2api.
	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage?provider=sub2api", nil, yybbCookies)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unassigned provider, got %d body=%s", res.Code, res.Body.String())
	}

	// guest has no token providers -> 403.
	guestCookies := loginTestUser(t, handler, "guest", "guest-pass")
	res = doJSONRequest(t, handler, http.MethodGet, "/api/token-usage", nil, guestCookies)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for guest token-usage, got %d body=%s", res.Code, res.Body.String())
	}
	res = doJSONRequest(t, handler, http.MethodGet, "/api/admin/token-providers", nil, guestCookies)
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for guest admin token-providers, got %d body=%s", res.Code, res.Body.String())
	}
}
