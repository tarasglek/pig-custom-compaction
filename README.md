# pig-custom-compaction

Compacts PiG sessions with the models you choose, not the session's. A Go extension: no Node process.

`~/.pig/agent/custom-compaction.json`:

```json
{ "models": ["claude-bridge/claude-haiku-5-5", "openrouter/z-ai/glm-5.3-flash"] }
```

- Models of the session's own provider go first, then the rest in order.
- A model that is missing, fails, or is too small for the conversation is skipped.
- If none works, or the file is broken, the compaction is cancelled with an error.
  The session's model is never used. Fix the list, or switch model.
- Without the file, PiG compacts as usual.
- The conversation can go to every provider in the list.
- With pig-secret-fence (after 0.1.0), secrets are hidden before the text is sent.
- `/tree` branch summaries still use the session's model.

PiG's own overrides apply:

- `models.json`, `modelOverrides.<id>.contextWindow` and `maxTokens`: the size of a model, both
  for when a session compacts and for what a summary model is sent.
- `settings.json`, `compaction.modelOverrides.<provider/id>`: `reserveTokens` and
  `keepRecentTokens` of the session's model.

Changes to the file apply to the next compaction.

Test, with no real model: `FENCE=<pig-secret-fence>/extensions/pig-secret-fence python3 test/e2e.py`
