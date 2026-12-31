# pig-custom-compaction

Compacts PiG sessions with the models you choose, not the session's. A Go extension: no Node process.

`~/.pig/agent/custom-compaction.json`:

```json
{ "models": ["claude-bridge/claude-haiku-5-5", "openrouter/z-ai/glm-5.3-flash"] }
```

- The session provider's models go first, then the rest in order. Only listed
  models are used. Virtual models are refused: they can route elsewhere.
- A missing or broken config, or no working candidate, cancels compaction. This
  applies only while the extension is loaded. `/tree` summaries are separate.
- Each candidate gets at most one summary request. The extension estimates three
  bytes per token and reserves up to 16,000 output tokens. It does not chunk or
  silently drop old messages to fit. If none fits, configure a larger allowed
  model or start a new session. An interrupted turn won't retry after cancellation.
- After the list fails, the duplicate automatic check on the same history is
  skipped. A new reply, an overflow, or manual `/compact` can try again.

The conversation can go to every provider listed. If you rely on a scrubber,
add `"requireScrub": true` alongside `"models"`. This requires one synchronous
`secret-fence:scrubbed` reply to `secret-fence:scrub` before any request.
Without the flag, no reply means send unchanged, even if the listener failed.
Malformed or duplicate replies cancel compaction either way.

PiG's own overrides apply:

- `models.json`, `modelOverrides.<id>.contextWindow` and `maxTokens`: the size of a model, both
  for when a session compacts and for what a summary model is sent.
- `settings.json`, `compaction.modelOverrides.<provider/id>`: `reserveTokens` and
  `keepRecentTokens` of the session's model.

The file is read on each attempt. Use `/compact` to retry after editing it.

Test with a local fake provider: `python3 test/e2e.py`. Set `FENCE` to the
scrubber extension directory to include the shell-output and duplicate-reply checks.
