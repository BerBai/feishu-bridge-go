package feishu

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BerBai/feishu-bridge-go/internal/config"
)

func TestAccountsBase(t *testing.T) {
	cases := map[string]string{
		"https://open.feishu.cn":     "https://accounts.feishu.cn",
		"https://open.larksuite.com": "https://accounts.larksuite.com",
		"https://open.feishu.cn/":    "https://accounts.feishu.cn",
		"http://127.0.0.1:1234":      "http://127.0.0.1:1234",
	}
	for in, want := range cases {
		if got := accountsBase(in); got != want {
			t.Errorf("accountsBase(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAppScopesParsesScopeField(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/oauth/v3/token" {
			t.Errorf("path = %s", r.URL.Path)
		}
		var req map[string]string
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["grant_type"] != "client_credentials" || req["client_id"] != "cli_test" {
			t.Errorf("bad request: %v", req)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "access_token": "secret-token-must-not-leak",
			"scope": "im:message im:chat:readonly",
		})
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Feishu.AppID = "cli_test"
	cfg.Feishu.AppSecret = "fake"
	cfg.Feishu.Domain = srv.URL
	scopes, err := New(cfg, nil).AppScopes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) != 2 || scopes[0] != "im:message" || scopes[1] != "im:chat:readonly" {
		t.Fatalf("scopes = %v", scopes)
	}
}

func TestAppScopesErrorDoesNotLeakBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 20068, "error": "invalid_scope", "access_token": "secret-token-must-not-leak",
		})
	}))
	defer srv.Close()
	cfg := &config.Config{}
	cfg.Feishu.AppID = "cli_test"
	cfg.Feishu.AppSecret = "fake"
	cfg.Feishu.Domain = srv.URL
	_, err := New(cfg, nil).AppScopes(context.Background())
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error leaks body: %v", err)
	}
}
