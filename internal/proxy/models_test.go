package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jauharibill/aswap/internal/config"
)

func TestListModelsReadsAnOpenAIStyleList(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"zeta-1"},{"id":"alpha-2"},{"id":"zeta-1"},{"id":""}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "mine", BaseURL: srv.URL, APIKey: "sk-test"}
	models, err := ListModels(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer sk-test" {
		t.Fatalf("authorization = %q, want the provider's own key", gotAuth)
	}
	if strings.Join(models, ",") != "alpha-2,zeta-1" {
		t.Fatalf("models = %v, want sorted and without duplicates", models)
	}
}

func TestListModelsUsesTheAnthropicHeaders(t *testing.T) {
	var key, version string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, version = r.Header.Get("x-api-key"), r.Header.Get("anthropic-version")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-5-5"}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "anth", Type: config.APIAnthropic, BaseURL: srv.URL, APIKey: "sk-ant"}
	if _, err := ListModels(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	if key != "sk-ant" || version == "" {
		t.Fatalf("x-api-key = %q, anthropic-version = %q", key, version)
	}
}

func TestListModelsFollowsPagination(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		after := r.URL.Query().Get("after_id")
		if after == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"one"},{"id":"two"}],"has_more":true,"last_id":"two"}`))
			return
		}
		if after != "two" {
			t.Errorf("after_id = %q", after)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"three"}],"has_more":false}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "paged", BaseURL: srv.URL, APIKey: "sk"}
	models, err := ListModels(context.Background(), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(models, ",") != "one,three,two" || pages != 2 {
		t.Fatalf("models = %v after %d page(s)", models, pages)
	}
}

func TestListModelsNamesTheProblem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key"}}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "bad", BaseURL: srv.URL, APIKey: "sk-wrong"}
	_, err := ListModels(context.Background(), p, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid api key") {
		t.Fatalf("err = %v, want the upstream message", err)
	}

	if _, err := ListModels(context.Background(), config.Provider{Name: "keyless", BaseURL: srv.URL}, nil); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Fatalf("keyless err = %v", err)
	}
	t.Setenv("ASWAP_NOKEY", "")
	if _, err := ListModels(context.Background(), config.Provider{Name: "envless", APIKeyEnv: "ASWAP_NOKEY"}, nil); err == nil || !strings.Contains(err.Error(), "ASWAP_NOKEY") {
		t.Fatalf("env err = %v, want the variable named", err)
	}
	if _, err := ListModels(context.Background(), config.Provider{Name: "claude", Auth: config.AuthClaudeOAuth}, nil); err == nil {
		t.Fatal("the subscription provider has no list to ask for")
	}
}

func TestListModelsAddsConfiguredHeaders(t *testing.T) {
	var org string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		org = r.Header.Get("X-Org")
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer srv.Close()

	p := config.Provider{Name: "h", BaseURL: srv.URL, APIKey: "k", Headers: map[string]string{"X-Org": "team"}}
	if _, err := ListModels(context.Background(), p, nil); err != nil {
		t.Fatal(err)
	}
	if org != "team" {
		t.Fatalf("X-Org = %q", org)
	}
}
