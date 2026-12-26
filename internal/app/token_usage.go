package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type openClawProviderConfig struct {
	Name    string
	BaseURL string
	APIKey  string
}

type tokenUsageQuota struct {
	Limit     float64 `json:"limit"`
	Used      float64 `json:"used"`
	Remaining float64 `json:"remaining"`
	Unit      string  `json:"unit"`
}

type tokenUsageSubscription struct {
	DailyLimitUSD      *float64 `json:"dailyLimitUsd,omitempty"`
	DailyUsageUSD      float64  `json:"dailyUsageUsd"`
	DailyResetAt       string   `json:"dailyResetAt,omitempty"`
	WeeklyLimitUSD     *float64 `json:"weeklyLimitUsd,omitempty"`
	WeeklyUsageUSD     float64  `json:"weeklyUsageUsd"`
	WeeklyWindowStart  string   `json:"weeklyWindowStart,omitempty"`
	WeeklyResetAt      string   `json:"weeklyResetAt,omitempty"`
	MonthlyLimitUSD    *float64 `json:"monthlyLimitUsd,omitempty"`
	MonthlyUsageUSD    float64  `json:"monthlyUsageUsd"`
	MonthlyWindowStart string   `json:"monthlyWindowStart,omitempty"`
	MonthlyResetAt     string   `json:"monthlyResetAt,omitempty"`
	ExpiresAt          string   `json:"expiresAt,omitempty"`
}

type tokenUsageTotals struct {
	Requests            int64   `json:"requests"`
	InputTokens         int64   `json:"inputTokens"`
	OutputTokens        int64   `json:"outputTokens"`
	CacheReadTokens     int64   `json:"cacheReadTokens"`
	CacheCreationTokens int64   `json:"cacheCreationTokens"`
	TotalTokens         int64   `json:"totalTokens"`
	Cost                float64 `json:"cost"`
	ActualCost          float64 `json:"actualCost"`
}

type tokenModelStat struct {
	Model               string  `json:"model"`
	Requests            int64   `json:"requests"`
	InputTokens         int64   `json:"inputTokens"`
	OutputTokens        int64   `json:"outputTokens"`
	CacheReadTokens     int64   `json:"cacheReadTokens"`
	CacheCreationTokens int64   `json:"cacheCreationTokens"`
	TotalTokens         int64   `json:"totalTokens"`
	ActualCost          float64 `json:"actualCost"`
}

type tokenDailyUsage struct {
	Date            string  `json:"date"`
	Requests        int64   `json:"requests"`
	InputTokens     int64   `json:"inputTokens"`
	OutputTokens    int64   `json:"outputTokens"`
	CacheReadTokens int64   `json:"cacheReadTokens"`
	TotalTokens     int64   `json:"totalTokens"`
	ActualCost      float64 `json:"actualCost"`
}

type tokenUsageResponse struct {
	hasToday       bool
	Provider       string                  `json:"provider"`
	ProviderLabel  string                  `json:"providerLabel"`
	Providers      []string                `json:"providers"`
	ProviderLabels map[string]string       `json:"providerLabels,omitempty"`
	IsValid        bool                    `json:"isValid"`
	Status         string                  `json:"status"`
	Mode           string                  `json:"mode,omitempty"`
	PlanName       string                  `json:"planName,omitempty"`
	Unit           string                  `json:"unit,omitempty"`
	Balance        *float64                `json:"balance,omitempty"`
	Remaining      *float64                `json:"remaining,omitempty"`
	Quota          *tokenUsageQuota        `json:"quota,omitempty"`
	Subscription   *tokenUsageSubscription `json:"subscription,omitempty"`
	Today          tokenUsageTotals        `json:"today"`
	Total          tokenUsageTotals        `json:"total"`
	RPM            float64                 `json:"rpm,omitempty"`
	TPM            float64                 `json:"tpm,omitempty"`
	AvgMs          float64                 `json:"averageDurationMs,omitempty"`
	ModelStats     []tokenModelStat        `json:"modelStats"`
	DailyUsage     []tokenDailyUsage       `json:"dailyUsage"`
	CheckedAt      time.Time               `json:"checkedAt"`
}

type tokenUsageService struct {
	configPath  string
	weixinPath  string
	aliasesPath string
	aliasesMu   sync.RWMutex
	httpClient  *http.Client
}

func newTokenUsageService(storageRoot, metadataDirectory string) *tokenUsageService {
	return &tokenUsageService{
		configPath:  filepath.Join(storageRoot, "openclaw.json"),
		weixinPath:  strings.TrimSpace(os.Getenv("OPENCLAW_WEIXIN_CONFIG")),
		aliasesPath: filepath.Join(metadataDirectory, "token_aliases.json"),
		httpClient: &http.Client{
			Timeout: 8 * time.Second,
		},
	}
}

func (t *tokenUsageService) loadAliases() map[string]string {
	t.aliasesMu.RLock()
	defer t.aliasesMu.RUnlock()
	data, err := os.ReadFile(t.aliasesPath)
	if err != nil {
		return map[string]string{}
	}
	var raw map[string]string
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return map[string]string{}
	}
	cleaned := make(map[string]string, len(raw))
	for k, v := range raw {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key != "" && val != "" {
			cleaned[key] = val
		}
	}
	return cleaned
}

func (t *tokenUsageService) saveAliases(input map[string]string) (map[string]string, error) {
	cleaned := make(map[string]string, len(input))
	for k, v := range input {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || val == "" {
			continue
		}
		if len([]rune(val)) > 48 {
			return nil, errors.New("别名长度不能超过 48 个字符")
		}
		cleaned[key] = val
	}
	t.aliasesMu.Lock()
	defer t.aliasesMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(t.aliasesPath), 0o750); err != nil {
		return nil, err
	}
	encoded, err := json.MarshalIndent(cleaned, "", "  ")
	if err != nil {
		return nil, err
	}
	tmpPath := t.aliasesPath + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, t.aliasesPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	return cleaned, nil
}

func (t *tokenUsageService) loadProviders() ([]openClawProviderConfig, error) {
	data, err := os.ReadFile(t.configPath)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Models struct {
			Providers map[string]struct {
				BaseURL string `json:"baseUrl"`
				APIKey  string `json:"apiKey"`
			} `json:"providers"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("解析 openclaw.json 失败: %w", err)
	}
	providers := make([]openClawProviderConfig, 0, len(raw.Models.Providers))
	for name, cfg := range raw.Models.Providers {
		baseURL := strings.TrimSpace(cfg.BaseURL)
		apiKey := strings.TrimSpace(cfg.APIKey)
		if baseURL == "" || apiKey == "" {
			continue
		}
		providers = append(providers, openClawProviderConfig{
			Name:    name,
			BaseURL: baseURL,
			APIKey:  apiKey,
		})
	}
	sort.Slice(providers, func(i, j int) bool {
		if providers[i].Name == "sub2api" {
			return true
		}
		if providers[j].Name == "sub2api" {
			return false
		}
		return providers[i].Name < providers[j].Name
	})
	if t.weixinPath != "" {
		if weixin, ok := readWeixinProvider(t.weixinPath); ok {
			for _, existing := range providers {
				if existing.APIKey == weixin.APIKey || existing.Name == weixin.Name {
					return providers, nil
				}
			}
			providers = append(providers, weixin)
		}
	}
	return providers, nil
}

func (t *tokenUsageService) providerNames() []string {
	providers, err := t.loadProviders()
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(providers))
	for _, p := range providers {
		names = append(names, p.Name)
	}
	return names
}

func (t *tokenUsageService) allowedProviders(principal authPrincipal) []openClawProviderConfig {
	all, err := t.loadProviders()
	if err != nil || len(all) == 0 {
		return nil
	}
	if principal.isAdmin() {
		return all
	}
	if len(principal.TokenProviders) == 0 {
		return nil
	}
	allowedSet := make(map[string]struct{}, len(principal.TokenProviders))
	for _, name := range principal.TokenProviders {
		allowedSet[strings.TrimSpace(name)] = struct{}{}
	}
	filtered := make([]openClawProviderConfig, 0, len(allowedSet))
	for _, p := range all {
		if _, ok := allowedSet[p.Name]; ok {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

func (t *tokenUsageService) usageEndpoint(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.HasSuffix(trimmed, "/v1") {
		return trimmed + "/usage"
	}
	return trimmed + "/v1/usage"
}

func (t *tokenUsageService) fetchUsage(ctx context.Context, provider openClawProviderConfig, providerNames []string) (tokenUsageResponse, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, t.usageEndpoint(provider.BaseURL), nil)
	if err != nil {
		return tokenUsageResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+provider.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return tokenUsageResponse{}, fmt.Errorf("无法连接用量服务: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return tokenUsageResponse{}, fmt.Errorf("用量接口返回 %d", resp.StatusCode)
	}

	var raw struct {
		IsValid   bool     `json:"isValid"`
		Status    string   `json:"status"`
		Mode      string   `json:"mode"`
		PlanName  string   `json:"planName"`
		Unit      string   `json:"unit"`
		Balance   *float64 `json:"balance"`
		Remaining *float64 `json:"remaining"`
		Quota     *struct {
			Limit     float64 `json:"limit"`
			Used      float64 `json:"used"`
			Remaining float64 `json:"remaining"`
			Unit      string  `json:"unit"`
		} `json:"quota"`
		Subscription *struct {
			DailyLimitUSD      *float64 `json:"daily_limit_usd"`
			DailyUsageUSD      float64  `json:"daily_usage_usd"`
			DailyWindowStart   string   `json:"daily_window_start"`
			WeeklyLimitUSD     *float64 `json:"weekly_limit_usd"`
			WeeklyUsageUSD     float64  `json:"weekly_usage_usd"`
			WeeklyWindowStart  string   `json:"weekly_window_start"`
			MonthlyLimitUSD    *float64 `json:"monthly_limit_usd"`
			MonthlyUsageUSD    float64  `json:"monthly_usage_usd"`
			MonthlyWindowStart string   `json:"monthly_window_start"`
			ExpiresAt          string   `json:"expires_at"`
		} `json:"subscription"`
		Usage struct {
			AverageDurationMs float64 `json:"average_duration_ms"`
			RPM               float64 `json:"rpm"`
			TPM               float64 `json:"tpm"`
			Today             *struct {
				Requests            int64   `json:"requests"`
				InputTokens         int64   `json:"input_tokens"`
				OutputTokens        int64   `json:"output_tokens"`
				CacheReadTokens     int64   `json:"cache_read_tokens"`
				CacheCreationTokens int64   `json:"cache_creation_tokens"`
				TotalTokens         int64   `json:"total_tokens"`
				Cost                float64 `json:"cost"`
				ActualCost          float64 `json:"actual_cost"`
			} `json:"today"`
			Total struct {
				Requests            int64   `json:"requests"`
				InputTokens         int64   `json:"input_tokens"`
				OutputTokens        int64   `json:"output_tokens"`
				CacheReadTokens     int64   `json:"cache_read_tokens"`
				CacheCreationTokens int64   `json:"cache_creation_tokens"`
				TotalTokens         int64   `json:"total_tokens"`
				Cost                float64 `json:"cost"`
				ActualCost          float64 `json:"actual_cost"`
			} `json:"total"`
		} `json:"usage"`
		ModelStats []struct {
			Model               string  `json:"model"`
			Requests            int64   `json:"requests"`
			InputTokens         int64   `json:"input_tokens"`
			OutputTokens        int64   `json:"output_tokens"`
			CacheReadTokens     int64   `json:"cache_read_tokens"`
			CacheCreationTokens int64   `json:"cache_creation_tokens"`
			TotalTokens         int64   `json:"total_tokens"`
			ActualCost          float64 `json:"actual_cost"`
		} `json:"model_stats"`
		DailyUsage []struct {
			Date            string  `json:"date"`
			Requests        int64   `json:"requests"`
			InputTokens     int64   `json:"input_tokens"`
			OutputTokens    int64   `json:"output_tokens"`
			CacheReadTokens int64   `json:"cache_read_tokens"`
			TotalTokens     int64   `json:"total_tokens"`
			ActualCost      float64 `json:"actual_cost"`
		} `json:"daily_usage"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4*1024*1024)).Decode(&raw); err != nil {
		return tokenUsageResponse{}, fmt.Errorf("解析用量数据失败: %w", err)
	}

	status := strings.TrimSpace(raw.Status)
	if status == "" && raw.IsValid {
		status = "active"
	}
	result := tokenUsageResponse{
		Provider:  provider.Name,
		Providers: providerNames,
		IsValid:   raw.IsValid,
		Status:    status,
		Mode:      raw.Mode,
		PlanName:  strings.TrimSpace(raw.PlanName),
		Unit:      strings.TrimSpace(raw.Unit),
		Balance:   raw.Balance,
		Remaining: raw.Remaining,
		RPM:       raw.Usage.RPM,
		TPM:       raw.Usage.TPM,
		AvgMs:     raw.Usage.AverageDurationMs,
		Total: tokenUsageTotals{
			Requests:            raw.Usage.Total.Requests,
			InputTokens:         raw.Usage.Total.InputTokens,
			OutputTokens:        raw.Usage.Total.OutputTokens,
			CacheReadTokens:     raw.Usage.Total.CacheReadTokens,
			CacheCreationTokens: raw.Usage.Total.CacheCreationTokens,
			TotalTokens:         raw.Usage.Total.TotalTokens,
			Cost:                raw.Usage.Total.Cost,
			ActualCost:          raw.Usage.Total.ActualCost,
		},
		ModelStats: make([]tokenModelStat, 0, len(raw.ModelStats)),
		DailyUsage: make([]tokenDailyUsage, 0, len(raw.DailyUsage)),
		CheckedAt:  time.Now().UTC(),
	}
	if raw.Usage.Today != nil {
		result.hasToday = true
		result.Today = tokenUsageTotals{
			Requests:            raw.Usage.Today.Requests,
			InputTokens:         raw.Usage.Today.InputTokens,
			OutputTokens:        raw.Usage.Today.OutputTokens,
			CacheReadTokens:     raw.Usage.Today.CacheReadTokens,
			CacheCreationTokens: raw.Usage.Today.CacheCreationTokens,
			TotalTokens:         raw.Usage.Today.TotalTokens,
			Cost:                raw.Usage.Today.Cost,
			ActualCost:          raw.Usage.Today.ActualCost,
		}
	}
	if raw.Quota != nil {
		result.Quota = &tokenUsageQuota{
			Limit:     raw.Quota.Limit,
			Used:      raw.Quota.Used,
			Remaining: raw.Quota.Remaining,
			Unit:      raw.Quota.Unit,
		}
	}
	if raw.Subscription != nil {
		sub := &tokenUsageSubscription{
			DailyLimitUSD:      raw.Subscription.DailyLimitUSD,
			DailyUsageUSD:      raw.Subscription.DailyUsageUSD,
			WeeklyLimitUSD:     raw.Subscription.WeeklyLimitUSD,
			WeeklyUsageUSD:     raw.Subscription.WeeklyUsageUSD,
			WeeklyWindowStart:  strings.TrimSpace(raw.Subscription.WeeklyWindowStart),
			MonthlyLimitUSD:    raw.Subscription.MonthlyLimitUSD,
			MonthlyUsageUSD:    raw.Subscription.MonthlyUsageUSD,
			MonthlyWindowStart: strings.TrimSpace(raw.Subscription.MonthlyWindowStart),
			ExpiresAt:          strings.TrimSpace(raw.Subscription.ExpiresAt),
		}
		if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw.Subscription.DailyWindowStart)); err == nil {
			sub.DailyResetAt = ts.Add(24 * time.Hour).Format(time.RFC3339)
		}
		if ts, err := time.Parse(time.RFC3339Nano, sub.WeeklyWindowStart); err == nil {
			sub.WeeklyResetAt = ts.Add(7 * 24 * time.Hour).Format(time.RFC3339)
		}
		if ts, err := time.Parse(time.RFC3339Nano, sub.MonthlyWindowStart); err == nil {
			sub.MonthlyResetAt = ts.Add(30 * 24 * time.Hour).Format(time.RFC3339)
		}
		result.Subscription = sub
	}
	for _, m := range raw.ModelStats {
		result.ModelStats = append(result.ModelStats, tokenModelStat{
			Model:               m.Model,
			Requests:            m.Requests,
			InputTokens:         m.InputTokens,
			OutputTokens:        m.OutputTokens,
			CacheReadTokens:     m.CacheReadTokens,
			CacheCreationTokens: m.CacheCreationTokens,
			TotalTokens:         m.TotalTokens,
			ActualCost:          m.ActualCost,
		})
	}
	sort.Slice(result.ModelStats, func(i, j int) bool {
		if result.ModelStats[i].ActualCost != result.ModelStats[j].ActualCost {
			return result.ModelStats[i].ActualCost > result.ModelStats[j].ActualCost
		}
		return result.ModelStats[i].TotalTokens > result.ModelStats[j].TotalTokens
	})

	for _, d := range raw.DailyUsage {
		result.DailyUsage = append(result.DailyUsage, tokenDailyUsage{
			Date:            d.Date,
			Requests:        d.Requests,
			InputTokens:     d.InputTokens,
			OutputTokens:    d.OutputTokens,
			CacheReadTokens: d.CacheReadTokens,
			TotalTokens:     d.TotalTokens,
			ActualCost:      d.ActualCost,
		})
	}
	sort.Slice(result.DailyUsage, func(i, j int) bool {
		return result.DailyUsage[i].Date > result.DailyUsage[j].Date
	})
	if len(result.DailyUsage) > 7 {
		result.DailyUsage = result.DailyUsage[:7]
	}

	return result, nil
}

func (s *Server) handleListTokenProviders(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	providers := s.tokenUsage.providerNames()
	if providers == nil {
		providers = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": providers,
		"aliases":   s.tokenUsage.loadAliases(),
	})
}

func (s *Server) handleSaveTokenProviderAliases(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var req struct {
		Aliases map[string]string `json:"aliases"`
	}
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, errors.New("请求格式错误"))
		return
	}
	saved, err := s.tokenUsage.saveAliases(req.Aliases)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	providers := s.tokenUsage.providerNames()
	if providers == nil {
		providers = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": providers,
		"aliases":   saved,
	})
}

func (s *Server) handleTokenUsage(w http.ResponseWriter, r *http.Request) {
	principal, ok := principalFromRequest(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, errors.New("请先登录"))
		return
	}
	allowed := s.tokenUsage.allowedProviders(principal)
	if len(allowed) == 0 {
		if principal.isAdmin() {
			writeError(w, http.StatusNotFound, errors.New("未在 openclaw.json 中检测到可用的 sub2api 配置"))
			return
		}
		writeError(w, http.StatusForbidden, errors.New("没有 Token 用量查询权限"))
		return
	}
	names := make([]string, 0, len(allowed))
	for _, p := range allowed {
		names = append(names, p.Name)
	}
	requested := strings.TrimSpace(r.URL.Query().Get("provider"))
	aliases := s.tokenUsage.loadAliases()
	labels := make(map[string]string, len(names))
	for _, name := range names {
		if alias := aliases[name]; alias != "" {
			labels[name] = alias
		} else {
			labels[name] = name
		}
	}
	if requested == "" && r.URL.Query().Get("overview") == "1" && len(allowed) > 1 {
		today := s.tokenUsage.fetchTodayByProvider(r.Context(), allowed)
		writeJSON(w, http.StatusOK, map[string]any{
			"providers":       names,
			"providerLabels":  labels,
			"todayByProvider": today,
			"checkedAt":       time.Now().UTC(),
		})
		return
	}
	selected := allowed[0]
	if requested != "" {
		found := false
		for _, p := range allowed {
			if p.Name == requested {
				selected = p
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusForbidden, errors.New("没有该 Provider 的查询权限"))
			return
		}
	}
	result, err := s.tokenUsage.fetchUsage(r.Context(), selected, names)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	result.ProviderLabels = labels
	result.ProviderLabel = labels[selected.Name]
	writeJSON(w, http.StatusOK, result)
}

// Missing entries indicate failed queries, distinct from accounts with zero usage.
func (t *tokenUsageService) fetchTodayByProvider(ctx context.Context, providers []openClawProviderConfig) map[string]tokenUsageTotals {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	today := make(map[string]tokenUsageTotals, len(providers))
	var mu sync.Mutex
	var wg sync.WaitGroup
	jobs := make(chan openClawProviderConfig)
	for range min(6, len(providers)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for provider := range jobs {
				usage, err := t.fetchUsage(ctx, provider, nil)
				if err == nil && usage.hasToday {
					mu.Lock()
					today[provider.Name] = usage.Today
					mu.Unlock()
				}
			}
		}()
	}
	for _, provider := range providers {
		if ctx.Err() != nil {
			break
		}
		jobs <- provider
	}
	close(jobs)
	wg.Wait()
	return today
}
