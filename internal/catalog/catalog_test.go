package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jauharibill/aswap/internal/config"
)

const sample = `{
 "zai": {"id":"zai","name":"Z.AI","npm":"@ai-sdk/openai-compatible","api":"https://api.z.ai/api/paas/v4","env":["ZHIPU_API_KEY"],
   "models":{"glm-5":{"id":"glm-5","name":"GLM 5","tool_call":true,"limit":{"context":200000}},
             "glm-img":{"id":"glm-img","modalities":{"output":["image"]}}}},
 "anthropic": {"id":"anthropic","name":"Anthropic","npm":"@ai-sdk/anthropic","env":["ANTHROPIC_API_KEY"],"models":{"claude-x":{"id":"claude-x"}}},
 "cf": {"id":"cf","name":"Cloudflare","npm":"@ai-sdk/openai-compatible","api":"https://api.cloudflare.com/client/v4/accounts/${CLOUDFLARE_ACCOUNT_ID}/ai/v1","env":["CLOUDFLARE_ACCOUNT_ID","CLOUDFLARE_API_KEY"],"models":{}},
 "bedrock": {"id":"bedrock","name":"Bedrock","npm":"@ai-sdk/amazon-bedrock","models":{}}
}`

func TestParseKeepsCallableProviders(t *testing.T) {
	ps, err := Parse([]byte(sample))
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 3 {
		t.Fatalf("providers = %+v", ps)
	}
	if _, ok := Find(ps, "bedrock"); ok {
		t.Fatal("bedrock needs its own SDK and should be left out")
	}
	z, _ := Find(ps, "zai")
	if z.Type != config.APIOpenAI || z.KeyEnv != "ZHIPU_API_KEY" || len(z.Models) != 1 || z.Models[0].Context != 200000 {
		t.Fatalf("zai = %+v", z)
	}
	a, _ := Find(ps, "anthropic")
	if a.Type != config.APIAnthropic || a.BaseURL != "https://api.anthropic.com/v1" {
		t.Fatalf("anthropic = %+v", a)
	}
	cf, _ := Find(ps, "cf")
	if len(cf.Vars) != 1 || cf.Vars[0] != "CLOUDFLARE_ACCOUNT_ID" || cf.KeyEnv != "CLOUDFLARE_API_KEY" {
		t.Fatalf("cf = %+v", cf)
	}
	if _, err := cf.URL(nil); err == nil {
		t.Fatal("missing var should fail")
	}
	u, err := cf.URL(map[string]string{"CLOUDFLARE_ACCOUNT_ID": "abc"})
	if err != nil || u != "https://api.cloudflare.com/client/v4/accounts/abc/ai/v1" {
		t.Fatalf("url = %q, %v", u, err)
	}
}

func TestSearchPutsExactFirst(t *testing.T) {
	ps := []Provider{{ID: "zai-coding", Name: "Z.AI Coding"}, {ID: "zai", Name: "Z.AI"}, {ID: "openai", Name: "OpenAI"}}
	got := Search(ps, "ZAI")
	if len(got) != 2 || got[0].ID != "zai" {
		t.Fatalf("search = %+v", got)
	}
	if len(Search(ps, "")) != 3 {
		t.Fatal("empty query lists all")
	}
}

func TestLoadCachesAndFallsBack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ASWAP_HOME", home)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write([]byte(sample))
	}))
	t.Setenv("ASWAP_CATALOG_URL", srv.URL)
	if _, err := Load(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if hits != 1 {
		t.Fatalf("fetched %d times, want the cache on the second call", hits)
	}
	// A stale cache is still used when the network is down.
	old := filepath.Join(home, "catalog.json")
	past := mustTime(t, old)
	_ = os.Chtimes(old, past, past)
	srv.Close()
	ps, err := Load(context.Background(), nil)
	if err != nil || len(ps) != 3 {
		t.Fatalf("offline load = %d, %v", len(ps), err)
	}
}

func mustTime(t *testing.T, path string) time.Time {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime().AddDate(0, 0, -3)
}
