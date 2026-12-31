package customcompaction

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestOwnFirst(t *testing.T) {
	models := []string{"claude-bridge/haiku", "shared/luna", "shared/b"}
	for provider, want := range map[string]string{
		"claude-bridge": "claude-bridge/haiku shared/luna shared/b",
		"shared":        "shared/luna shared/b claude-bridge/haiku",
		"share":         "claude-bridge/haiku shared/luna shared/b",
		"":              "claude-bridge/haiku shared/luna shared/b",
	} {
		if got := strings.Join(ownFirst(models, provider), " "); got != want {
			t.Errorf("%q: got %s, want %s", provider, got, want)
		}
	}
}

func TestFits(t *testing.T) {
	if !fits(strings.Repeat("x", 600_000), 16_000, 272_000) || fits(strings.Repeat("x", 900_000), 16_000, 272_000) || !fits("x", 16_000, 0) {
		t.Error("wrong size limit")
	}
}

func TestPromptBudgetIncludesSystem(t *testing.T) {
	if fits(strings.Repeat("x", 300), 100, 200) {
		t.Fatal("no room for the system prompt")
	}
}

func TestPrompt(t *testing.T) {
	var p preparation
	if err := json.Unmarshal([]byte(`{
		"messagesToSummarize":[{"role":"branchSummary","summary":"branch note"},
			{"role":"custom","content":"custom note"},
			{"role":"bashExecution","command":"hidden","output":"excluded","excludeFromContext":true}],
		"turnPrefixMessages":[{"role":"bashExecution","command":"echo ok","output":"visible output"}],
		"previousSummary":"earlier note"}`), &p); err != nil {
		t.Fatal(err)
	}
	text, err := buildPrompt(p, "special focus")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"branch note", "custom note", "visible output", "unfinished", "earlier note", "special focus"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(text, "excluded") {
		t.Fatal("included excluded shell output")
	}
}

func TestFiles(t *testing.T) {
	var p preparation
	if err := json.Unmarshal([]byte(`{"fileOps":{"read":["b","a","w"],"written":["w"],"edited":["w","e"]}}`), &p); err != nil {
		t.Fatal(err)
	}
	read, modified := files(p)
	if !slices.Equal(read, []string{"a", "b"}) || !slices.Equal(modified, []string{"e", "w"}) {
		t.Errorf("read %v, modified %v", read, modified)
	}
	if read, modified = files(preparation{}); read == nil || modified == nil {
		t.Error("nil list would be saved as null")
	}
}

func TestReplyText(t *testing.T) {
	block := []any{map[string]any{"type": "thinking", "thinking": "no"}, map[string]any{"type": "text", "text": "yes"}}
	if got, err := replyText(map[string]any{"stopReason": "stop", "content": block}); got != "yes" || err != nil {
		t.Errorf("got %q, %v", got, err)
	}
	for _, bad := range []map[string]any{nil, {"stopReason": "stop"}, {"stopReason": "length", "content": block}, {"stopReason": "error"}} {
		if _, err := replyText(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}
