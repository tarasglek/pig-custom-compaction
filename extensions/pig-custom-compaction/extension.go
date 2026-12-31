// Package customcompaction summarises with the listed models only.
package customcompaction

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const systemPrompt = `You are a context summarization assistant. Read a conversation between a user and an AI assistant, then produce a structured summary in the exact format specified.

Do NOT continue the conversation. Do NOT respond to any questions in the conversation. ONLY output the structured summary.`

const format = `Summarize the conversation above so another LLM can continue the work. If <previous-summary> is present, merge into it: keep what still holds, update progress and next steps.

Use this EXACT format:

## Goal
[What the user wants to achieve; several items if the session covers several tasks]

## Constraints & Preferences
- [What the user asked for or ruled out, or "(none)"]

## Progress
### Done
- [x] [Finished work]

### In Progress
- [ ] [Current work]

### Blocked
- [What is in the way, if anything]

## Key Decisions
- **[Decision]**: [Why]

## Next Steps
1. [What comes next, in order]

## Critical Context
- [Every fact the work may need later: names, codes, numbers, URLs, anything marked important, wherever in the conversation it stands]

Be concise. Preserve exact file paths, function names, commands and error messages.`

type config struct {
	Models       []string
	RequireScrub bool
}

func loadConfig() (config, error) {
	path := os.Getenv("PIG_CUSTOM_COMPACTION_CONFIG")
	if path == "" {
		dir, err := sdk.AgentDir()
		if err != nil {
			return config{}, err
		}
		path = filepath.Join(dir, "custom-compaction.json")
	}
	raw, err := os.ReadFile(path)
	var c config
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return c, err
}

type preparation struct {
	FirstKeptEntryID string                                   `json:"firstKeptEntryId"`
	TokensBefore     int                                      `json:"tokensBefore"`
	Messages         []map[string]any                         `json:"messagesToSummarize"`
	TurnPrefix       []map[string]any                         `json:"turnPrefixMessages"`
	PreviousSummary  string                                   `json:"previousSummary"`
	FileOps          struct{ Read, Written, Edited []string } `json:"fileOps"`
}

func Extension() *sdk.Extension {
	ext := sdk.New("pig-custom-compaction")
	var failedLeaf atomic.Pointer[string]
	ext.OnEvent("session_before_compact", func(ctx sdk.Context, data map[string]any) (result any, err error) {
		// Returning nil or a handler error lets PiG fall back to the session model.
		cancel := map[string]any{"cancel": true}
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("%v", r)
			}
			if err != nil {
				ctx.Notify("custom-compaction: "+err.Error(), "error")
				result, err = cancel, nil
			}
		}()
		// PiG checks the same reply after the turn and again before the next prompt.
		var leaf *string
		if data["reason"] == "threshold" {
			leaf, _ = ctx.GetLeafID()
			if last := failedLeaf.Load(); last != nil && leaf != nil && *last == *leaf {
				return cancel, nil
			}
		}
		cfg, err := loadConfig()
		if err != nil {
			return nil, err
		}
		var p preparation
		raw, err := json.Marshal(data["preparation"])
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		instructions, _ := data["customInstructions"].(string)
		prompt, err := buildPrompt(p, instructions)
		if err != nil {
			return nil, err
		}
		prompt, err = scrub(ctx, prompt, cfg.RequireScrub)
		if err != nil {
			return nil, err
		}
		for _, name := range ownFirst(cfg.Models, ctx.ModelProvider()) {
			summary, usage, err := summarise(ctx, name, prompt)
			if ctx.Err() != nil {
				return cancel, nil
			}
			if err != nil {
				ctx.Notify(fmt.Sprintf("custom-compaction: %s: %v", name, err), "warning")
				continue
			}
			failedLeaf.Store(nil)
			read, modified := files(p)
			return map[string]any{"compaction": map[string]any{
				"summary":          summary + fileTags("read-files", read) + fileTags("modified-files", modified),
				"firstKeptEntryId": p.FirstKeptEntryID,
				"tokensBefore":     p.TokensBefore,
				"usage":            usage,
				"details":          map[string]any{"readFiles": read, "modifiedFiles": modified, "model": name},
			}}, nil
		}
		failedLeaf.Store(leaf)
		return nil, errors.New("no configured model worked, so nothing was compacted")
	})
	return ext
}

var scrubs atomic.Int64

// The Go scrubber replies before Emit returns. Silence can also mean a listener failed.
func scrub(ctx sdk.Context, text string, required bool) (string, error) {
	id := fmt.Sprintf("custom-compaction-%d-%d", os.Getpid(), scrubs.Add(1))
	replies := make(chan map[string]any, 2)
	off, err := ctx.Events().On("secret-fence:scrubbed", func(_ sdk.Context, data any) error {
		if reply, _ := data.(map[string]any); reply["id"] == id {
			select {
			case replies <- reply:
			default:
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	defer off()
	if err := ctx.Events().Emit("secret-fence:scrub", map[string]any{"id": id, "text": text}); err != nil {
		return "", err
	}
	if len(replies) == 0 && !required {
		return text, nil
	}
	if len(replies) != 1 {
		return "", errors.New("expected exactly one scrub reply")
	}
	clean, ok := (<-replies)["text"].(string)
	if !ok {
		return "", errors.New("pig-secret-fence could not scan the conversation")
	}
	return clean, nil
}

func ownFirst(models []string, provider string) []string {
	var own, rest []string
	for _, m := range models {
		if strings.HasPrefix(m, provider+"/") {
			own = append(own, m)
		} else {
			rest = append(rest, m)
		}
	}
	return append(own, rest...)
}

func buildPrompt(p preparation, instructions string) (string, error) {
	messages := sdk.ConvertToLlm(slices.Concat(p.Messages, p.TurnPrefix))
	raw := make([]json.RawMessage, len(messages))
	for i, msg := range messages {
		b, err := json.Marshal(msg)
		if err != nil {
			return "", err
		}
		raw[i] = b
	}
	text, err := sdk.SerializeConversation(raw)
	if err != nil {
		return "", err
	}
	prompt := "<conversation>\n" + text + "\n</conversation>\n\n"
	if p.PreviousSummary != "" {
		prompt += "<previous-summary>\n" + p.PreviousSummary + "\n</previous-summary>\n\n"
	}
	prompt += format
	if len(p.TurnPrefix) > 0 {
		prompt += "\nThe last turn is unfinished. Preserve its original request, progress and context needed to continue."
	}
	if instructions != "" {
		prompt += "\n\nAdditional focus: " + instructions
	}
	return prompt, nil
}

// Three bytes per token is a heuristic, not a tokenizer. Providers can still reject a request.
func fits(prompt string, output, window float64) bool {
	return window == 0 || float64((len(systemPrompt)+len(prompt)+2)/3)+output <= window
}

func summarise(ctx sdk.Context, name, prompt string) (string, any, error) {
	provider, id, ok := strings.Cut(name, "/")
	if !ok {
		return "", nil, errors.New("want provider/model")
	}
	registry := ctx.ModelRegistry()
	model, err := registry.Find(provider, id)
	if err != nil {
		return "", nil, err
	}
	if model == nil {
		return "", nil, errors.New("model not found")
	}
	if model["api"] == "pi-virtual" {
		return "", nil, errors.New("virtual models can route outside the list")
	}
	window, _ := model["contextWindow"].(float64)
	output := 16000.0
	if limit, _ := model["maxTokens"].(float64); limit > 0 {
		output = min(output, limit)
	}
	if !fits(prompt, output, window) {
		return "", nil, fmt.Errorf("estimated request exceeds %.0f-token window; configure a larger allowed model or start a new session", window)
	}
	stream := registry.StreamSimple(model, map[string]any{
		"systemPrompt": systemPrompt,
		"messages":     []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": prompt}}}},
	}, map[string]any{"maxTokens": output, "cacheRetention": "none"})
	// Result can block after abort. Never wait for it before honouring Escape.
	reply := make(chan map[string]any, 1)
	go func() { reply <- stream.Result() }()
	select {
	case <-ctx.Done():
		return "", nil, ctx.Err()
	case message := <-reply:
		text, err := replyText(message)
		return text, message["usage"], err
	}
}

func replyText(message map[string]any) (string, error) {
	if reason, _ := message["stopReason"].(string); reason != "stop" {
		detail, _ := message["errorMessage"].(string)
		return "", fmt.Errorf("stopped with %q %s", reason, detail)
	}
	text, err := sdk.ContentText(message["content"], "")
	if err != nil || strings.TrimSpace(text) == "" {
		return "", errors.New("empty summary")
	}
	return text, nil
}

func files(p preparation) (read, modified []string) {
	modified = append([]string{}, p.FileOps.Written...)
	modified = append(modified, p.FileOps.Edited...)
	slices.Sort(modified)
	modified = slices.Compact(modified)
	read = []string{}
	for _, f := range p.FileOps.Read {
		if !slices.Contains(modified, f) {
			read = append(read, f)
		}
	}
	slices.Sort(read)
	return read, modified
}

func fileTags(tag string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "\n\n<" + tag + ">\n" + strings.Join(names, "\n") + "\n</" + tag + ">"
}
