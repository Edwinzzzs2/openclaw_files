package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTokenUsageWeixin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer wx-secret" || r.URL.Path != "/v1/usage" {
			t.Error("unexpected provider or endpoint")
			http.Error(w, "wrong key", 401)
			return
		}
		_, _ = w.Write([]byte(`{"isValid":true,"usage":{"today":{"requests":17}}}`))
	}))
	defer upstream.Close()
	secondary := filepath.Join(t.TempDir(), "weixin.json")
	t.Setenv("OPENCLAW_WEIXIN_CONFIG", secondary)
	handler, root := newTestServerWithAuth(t, "admin-pass")
	cookies := loginTestUser(t, handler, "admin", "admin-pass")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "openclaw.json"), `{"models":{"providers":{"main":{"baseUrl":"https://example.invalid","apiKey":"primary-key"}}}}`)
	config := `{
		"channels":{"openclaw-weixin":{"enabled":true}},
		"bindings":[{"match":{"channel":"telegram"},"agentId":"tg"},{"match":{"channel":"openclaw-weixin"},"agentId":"main"},{"match":{"channel":"openclaw-weixin"},"agentId":"mmm"}],
		"agents":{"defaults":{"model":{"primary":"wx/model","fallbacks":["other/model"]}},"entries":{"main":{},"mmm":{"model":"wx/second"},"tg":{"model":"other/model"}}},
		"models":{"providers":{"wx":{"baseUrl":"` + upstream.URL + `/v1","apiKey":"wx-secret"},"other":{"baseUrl":"https://example.invalid","apiKey":"unrelated-key"}}}
	}`
	write(secondary, config)
	res := doJSONRequest(t, handler, http.MethodGet, "/api/token-usage?provider="+url.QueryEscape("微信"), nil, cookies)
	var usage tokenUsageResponse
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &usage) != nil || usage.Today.Requests != 17 ||
		strings.Join(usage.Providers, ",") != "main,微信" || strings.Contains(res.Body.String(), "wx-secret") {
		t.Fatal("expected one additional Weixin provider with redacted credentials")
	}
	service := newTokenUsageService(root, t.TempDir())
	if got := service.allowedProviders(authPrincipal{TokenProviders: []string{"main"}}); len(got) != 1 || got[0].Name != "main" {
		t.Fatal("unassigned provider visible")
	}
	for _, invalid := range []string{
		"{", strings.ReplaceAll(config, "openclaw-weixin", "telegram"),
		strings.ReplaceAll(config, "wx-secret", "primary-key"),
		strings.ReplaceAll(config, "wx/second", "other/model"),
		strings.ReplaceAll(config, "true", "false"),
	} {
		write(secondary, invalid)
		if got := strings.Join(service.providerNames(), ","); got != "main" {
			t.Fatalf("unexpected providers: %s", got)
		}
	}
}
