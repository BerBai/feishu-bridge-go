package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// AppScopes returns the tenant scopes actually in effect for this app,
// probed via the OAuth client-credentials token endpoint: when no scope
// is requested, the response's scope field lists every activated
// application-identity permission (verified live 2026-12-28). There is
// no read-only "list my scopes" OpenAPI usable with a bot's own tenant
// token (application/v6 needs admin scopes), so this token probe is the
// equivalent. Limitation: scopes that are configured but not yet
// published/approved are not in effect and therefore not listed —
// which is exactly the state doctor needs to surface. The returned
// access token is discarded and never logged.
func (c *Client) AppScopes(ctx context.Context) ([]string, error) {
	c.track("oauth.token.scope_probe")
	payload, _ := json.Marshal(map[string]string{
		"grant_type":    "client_credentials",
		"client_id":     c.cfg.Feishu.AppID,
		"client_secret": c.cfg.Feishu.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		accountsBase(c.cfg.Feishu.Domain)+"/oauth/v3/token", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Code  int    `json:"code"`
		Scope string `json:"scope"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 scope 探测响应失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK || parsed.Code != 0 || parsed.Error != "" {
		// Never include the raw body: on success it carries a token.
		return nil, fmt.Errorf("scope 探测失败 HTTP %d code=%d error=%s", resp.StatusCode, parsed.Code, parsed.Error)
	}
	return strings.Fields(parsed.Scope), nil
}

// accountsBase maps the OpenAPI domain to the accounts domain that
// serves /oauth/v3/token (open.feishu.cn -> accounts.feishu.cn,
// open.larksuite.com -> accounts.larksuite.com). A domain without the
// open. prefix (e.g. a test server) is used as-is.
func accountsBase(domain string) string {
	domain = strings.TrimRight(strings.TrimSpace(domain), "/")
	if i := strings.Index(domain, "://open."); i >= 0 {
		return domain[:i+3] + "accounts." + domain[i+len("://open."):]
	}
	return domain
}
