package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dshills/plancritic/internal/eval"
)

func TestParseModels(t *testing.T) {
	specs, err := parseModels("z-ai/glm-5.3-flash, openai:gpt-6.1-sol,,z-ai/glm-5.3-flash")
	if err != nil || len(specs) != 2 || specs[1].Provider != "openai" {
		t.Fatalf("got %+v, %v", specs, err)
	}

	t.Setenv("PLANCRITIC_PROVIDER", "openrouter")
	t.Setenv("PLANCRITIC_MODEL", "openai/gpt-6.1-sol")
	specs, err = parseModels("")
	if err != nil || len(specs) != 1 || specs[0].Provider != "openrouter" || specs[0].Model != "openai/gpt-6.1-sol" {
		t.Errorf("env default: %+v, %v", specs, err)
	}
	t.Setenv("PLANCRITIC_MODEL", "")
	if _, err := parseModels(""); err == nil {
		t.Error("no --models and no PLANCRITIC_MODEL should fail")
	}
	if _, err := parseModels("mystery"); err == nil {
		t.Error("a model with no provider should fail")
	}
}

func TestSelectCases(t *testing.T) {
	all := []eval.Case{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	got, err := selectCases(all, "c, a")
	if err != nil || len(got) != 2 || got[0].ID != "c" || got[1].ID != "a" {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := selectCases(all, "a,zzz"); err == nil || !strings.Contains(err.Error(), "zzz") {
		t.Errorf("an unknown case should be named: %v", err)
	}
}

func TestOpenRouterPrices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[
			{"id":"z-ai/glm-5.3-flash","pricing":{"prompt":"0.00000015","completion":"0.0000005"}},
			{"id":"broken","pricing":{"prompt":"n/a","completion":"0"}}]}`))
	}))
	defer srv.Close()
	prices, err := openrouterPrices(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if p := prices["z-ai/glm-5.3-flash"]; p.Input != 0.15e-6 || p.Output != 0.5e-6 {
		t.Errorf("price = %+v", p)
	}
	if _, ok := prices["broken"]; ok {
		t.Error("an unparseable price should be skipped")
	}
}

func TestDryRun(t *testing.T) {
	var out, errOut bytes.Buffer
	code := run([]string{"--dry-run", "--corpus", "../../eval/corpus", "--models", "z-ai/glm-5.3-flash,openai:gpt-6.1-sol", "--runs", "2", "--cases", "link-service"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "1 cases, 5 seeded defects, 2 model(s) x 2 run(s): 8 reviews") {
		t.Errorf("dry run output: %s", out.String())
	}
	if code := run([]string{"--dry-run", "--corpus", "../../eval/corpus", "--models", "x"}, &out, &errOut); code != 1 {
		t.Errorf("a bad model should exit 1, got %d", code)
	}
}
