package main

import (
	"strings"
	"testing"
)

func TestHVORUMSnippet(t *testing.T) {
	if hvoRUM() != "" {
		t.Fatal("snippet without HVO env")
	}
	t.Setenv("HVO_RUM_TOKEN", `tok"</script><script>alert(1)</script>`)
	t.Setenv("HVO_RUM_COLLECT_URL", "https://api.nalyx.dev/api/tenant/v1/rum/collect")
	t.Setenv("HVO_RUM_SCRIPT_URL", "https://portal.nalyx.dev/hvo-rum.js")
	got := string(hvoRUM())
	if strings.Contains(got, "</script><script>alert") || !strings.Contains(got, `src="https://portal.nalyx.dev/hvo-rum.js"`) {
		t.Fatalf("snippet = %s", got)
	}
	t.Setenv("HVO_RUM_SCRIPT_URL", "javascript:alert(1)")
	if hvoRUM() != "" {
		t.Fatal("non-https script accepted")
	}
}
