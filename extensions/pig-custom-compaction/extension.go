// Package customcompaction summarises compactions with other models than the
// session's. If no configured model answers, the compaction is cancelled: the
// session's model is never used for it.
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

const maxTokens = 16000

type preparation struct {
	FirstKeptEntryID string                                          `json:"firstKeptEntryId"`
	TokensBefore     int                                             `json:"tokensBefore"`
	Messages         []json.RawMessage                               `json:"messagesToSummarize"`
	TurnPrefix       []json.RawMessage                               `json:"turnPrefixMessages"`
	PreviousSummary  string                                          `json:"previousSummary"`
	FileOps          struct{ Read, Written, Edited json.RawMessage } `json:"fileOps"`
}

func Extension() *sdk.Extension {
	ext := sdk.New("pig-custom-compaction")
	ext.OnEvent("session_before_compact", func(ctx sdk.Context, data map[string]any) (result any, err error) {
		// PiG compacts with the session's model when a handler fails.
		defer func() {
			if r := recover(); r != nil {
				result, err = refuse(ctx, fmt.Errorf("%v", r))
			}
		}()
		models, err := configuredModels()
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // not configured
		}
		if err != nil {
			return refuse(ctx, err)
		}
		var p preparation
		raw, err := json.Marshal(data["preparation"])
		if err == nil {
			err = json.Unmarshal(raw, &p)
		}
		if err != nil {
			return refuse(ctx, err)
		}
		instructions, _ := data["customInstructions"].(string)
		prompt, err := buildPrompt(p, instructions)
		if err != nil {
			return refuse(ctx, err)
		}
		if prompt, err = scrub(ctx, prompt); err != nil {
			return refuse(ctx, err)
		}
		for _, name := range ownFirst(models, ctx.ModelProvider()) {
			summary, err := summarise(ctx, name, prompt)
			if ctx.Err() != nil {
				return map[string]any{"cancel": true}, nil
			}
			if err != nil {
				ctx.Notify(fmt.Sprintf("custom-compaction: %s: %v", name, err), "warning")
				continue
			}
			read, modified := files(p)
			return map[string]any{"compaction": map[string]any{
				"summary":          summary + fileTags("read-files", read) + fileTags("modified-files", modified),
				"firstKeptEntryId": p.FirstKeptEntryID,
				"tokensBefore":     p.TokensBefore,
				"details":          map[string]any{"readFiles": read, "modifiedFiles": modified, "model": name},
			}}, nil
		}
		return refuse(ctx, errors.New("no configured model worked, so nothing was compacted"))
	})
	return ext
}

var scrubs atomic.Int64

// scrub has pig-secret-fence hide secrets, if it is installed. Emit returns
// after every listener has, so no reply means that nobody listens.
func scrub(ctx sdk.Context, text string) (string, error) {
	id := fmt.Sprintf("custom-compaction-%d-%d", os.Getpid(), scrubs.Add(1))
	replies := make(chan map[string]any, 1)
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
	select {
	case reply := <-replies:
		clean, ok := reply["text"].(string)
		if !ok {
			return "", errors.New("pig-secret-fence could not scan the conversation")
		}
		return clean, nil
	default:
		return text, nil
	}
}

func refuse(ctx sdk.Context, err error) (any, error) {
	ctx.Notify("custom-compaction: "+err.Error(), "error")
	return map[string]any{"cancel": true}, nil
}

// ownFirst moves the models of the session's provider to the front.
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

// outputLimit respects the model's own limit, which models.json can override.
func outputLimit(model map[string]any) float64 {
	if own, _ := model["maxTokens"].(float64); own > 0 {
		return min(own, maxTokens)
	}
	return maxTokens
}

// fits estimates three characters per token, which is low for prose, so that a
// request that is too large is not sent.
func fits(prompt string, output, window float64) bool {
	return window == 0 || float64(len(prompt)/3)+output <= window
}

func configuredModels() ([]string, error) {
	path := os.Getenv("PIG_CUSTOM_COMPACTION_CONFIG")
	if path == "" {
		dir, err := sdk.AgentDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(dir, "custom-compaction.json")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct{ Models []string }
	return config.Models, json.Unmarshal(raw, &config)
}

func buildPrompt(p preparation, instructions string) (string, error) {
	text, err := sdk.SerializeConversation(slices.Concat(p.Messages, p.TurnPrefix))
	if err != nil {
		return "", err
	}
	prompt := "<conversation>\n" + text + "\n</conversation>\n\n"
	if p.PreviousSummary != "" {
		prompt += "<previous-summary>\n" + p.PreviousSummary + "\n</previous-summary>\n\n"
	}
	prompt += format
	if instructions != "" {
		prompt += "\n\nAdditional focus: " + instructions
	}
	return prompt, nil
}

func summarise(ctx sdk.Context, name, prompt string) (string, error) {
	provider, id, ok := strings.Cut(name, "/")
	if !ok {
		return "", errors.New("want provider/model")
	}
	registry := ctx.ModelRegistry()
	model, err := registry.Find(provider, id)
	if err != nil {
		return "", err
	}
	if model == nil {
		return "", errors.New("model not found")
	}
	window, _ := model["contextWindow"].(float64)
	output := outputLimit(model)
	if !fits(prompt, output, window) {
		return "", errors.New("conversation too large for it")
	}
	reply := make(chan map[string]any, 1)
	go func() {
		// cacheRetention none also tells pig-claude-bridge this is a one-off call.
		reply <- registry.StreamSimple(model, map[string]any{
			"systemPrompt": systemPrompt,
			"messages":     []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": prompt}}}},
		}, map[string]any{"maxTokens": output, "cacheRetention": "none"}).Result()
	}()
	var message map[string]any
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case message = <-reply:
	}
	return replyText(message)
}

func replyText(message map[string]any) (string, error) {
	if reason, _ := message["stopReason"].(string); reason != "stop" {
		detail, _ := message["errorMessage"].(string)
		return "", fmt.Errorf("stopped with %q %s", reason, detail)
	}
	var text strings.Builder
	content, _ := message["content"].([]any)
	for _, block := range content {
		if b, _ := block.(map[string]any); b["type"] == "text" {
			s, _ := b["text"].(string)
			text.WriteString(s)
		}
	}
	if strings.TrimSpace(text.String()) == "" {
		return "", errors.New("empty summary")
	}
	return text.String(), nil
}

func files(p preparation) (read, modified []string) {
	list := func(raw json.RawMessage) (out []string) {
		_ = json.Unmarshal(raw, &out)
		return out
	}
	modified = append([]string{}, list(p.FileOps.Written)...)
	modified = append(modified, list(p.FileOps.Edited)...)
	slices.Sort(modified)
	modified = slices.Compact(modified)
	read = []string{}
	for _, f := range list(p.FileOps.Read) {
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
