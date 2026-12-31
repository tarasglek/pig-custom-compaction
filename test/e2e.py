#!/usr/bin/env python3
"""Runs real PiG against a fake model server in an empty agent directory.
No real model is called. FENCE=<path to pig-secret-fence> adds the secrets test."""
import http.server, json, os, pathlib, queue, subprocess, tempfile, threading, time

ROOT = pathlib.Path(__file__).resolve().parent.parent
WORK = pathlib.Path(tempfile.mkdtemp(prefix="pig-custom-compaction-"))
SECRET = "ghp" + "_a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
sent, bad, slow, usage = [], set(), set(), {"tokens": 100}

class Server(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        raw = self.rfile.read(int(self.headers["Content-Length"])).decode()
        model = json.loads(raw)["model"]
        sent.append((model, raw))
        if model in slow: time.sleep(8)
        if model in bad:
            self.send_response(400); self.end_headers(); self.wfile.write(b'{"error":{"message":"broken"}}'); return
        self.send_response(200); self.send_header("Content-Type", "text/event-stream"); self.end_headers()
        chunk = {"id": "x", "object": "chat.completion.chunk", "model": model}
        for c in ({**chunk, "choices": [{"index": 0, "delta": {"role": "assistant", "content": "summary by " + model}, "finish_reason": None}]},
                  {**chunk, "choices": [{"index": 0, "delta": {}, "finish_reason": "stop"}], "usage": {"prompt_tokens": usage["tokens"], "completion_tokens": 5, "total_tokens": usage["tokens"] + 5}}):
            try: self.wfile.write(f"data: {json.dumps(c)}\n\n".encode())
            except OSError: return
        self.wfile.write(b"data: [DONE]\n\n")

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Server)
threading.Thread(target=server.serve_forever, daemon=True).start()

agent = WORK / "agent"; agent.mkdir()
def provider(*models):
    return {"baseUrl": f"http://127.0.0.1:{server.server_port}/v1", "api": "openai-completions", "apiKey": "fake",
            "models": [{"id": m, "name": m, "contextWindow": w, "maxTokens": 32000, "input": ["text"], "reasoning": False,
                        "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}} for m, w in models]}
(agent / "models.json").write_text(json.dumps({"providers": {
    "pa": provider(("expensive", 1000000), ("haiku", 1000000)), "pb": provider(("other", 1000000), ("luna", 272000))}}))
(agent / "settings.json").write_text(json.dumps({"enableInstallTelemetry": False, "retry": {"enabled": False},
    "compaction": {"enabled": True, "keepRecentTokens": 50, "reserveTokens": 800000}}))

class Pig:
    def __init__(self, model, ext=True, fence=False, config='{"models":["pa/haiku","pb/luna"]}', more=()):
        file = agent / "custom-compaction.json"
        file.unlink(missing_ok=True)
        if config: file.write_text(config)
        sent.clear(); bad.clear(); slow.clear(); usage["tokens"] = 100; self.notes = []
        args = ["pig", "--mode", "rpc", "--agent-dir", str(agent), "--session-dir", str(WORK / "sessions"), "--no-skills",
                "--no-context-files", "--no-tools", "--model", model]
        if ext: args += ["-e", str(ROOT / "extensions/pig-custom-compaction")]
        for m in more: args += ["-e", str(m)]
        if fence: args += ["-e", os.environ["FENCE"]]
        self.p = subprocess.Popen(args, cwd=WORK, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=open(WORK / "stderr", "a"), text=True)
        self.q = queue.Queue(); self.n = 0
        threading.Thread(target=lambda: [self.q.put(l) for l in self.p.stdout], daemon=True).start()
    def send(self, **o):
        self.n += 1; self.p.stdin.write(json.dumps({"id": str(self.n), **o}) + "\n"); self.p.stdin.flush(); return str(self.n)
    def until(self, want, seconds=60):
        end = time.time() + seconds
        while time.time() < end:
            try: e = json.loads(self.q.get(timeout=0.5))
            except queue.Empty: continue
            if e.get("method") == "notify": self.notes.append(e["message"])
            if want(e): return e
        raise SystemExit(f"timeout, see {WORK}")
    def reply(self, id): return self.until(lambda e: e.get("type") == "response" and e.get("id") == id)
    def ask(self, text):
        self.send(type="prompt", message=text); self.until(lambda e: e.get("type") == "agent_end"); time.sleep(0.3)
    def chat(self, size=2000):
        self.ask("first " + "word " * (size // 5)); self.ask("second " + "x " * 300)
    def compact(self):
        sent.clear(); r = self.reply(self.send(type="compact"))
        return r.get("data", {}).get("summary") if r.get("success") else None, [m for m, _ in sent]
    def close(self): self.p.stdin.close(); self.p.wait(15)

fails = 0
def check(name, ok, detail=""):
    global fails; fails += not ok; print("ok  " if ok else "FAIL", name, "" if ok else detail, flush=True)

p = Pig("pa/expensive"); p.chat(); s, m = p.compact()
check("own provider first (a)", m == ["haiku"] and s == "summary by haiku", (s, m)); p.close()
p = Pig("pb/other"); p.chat(); s, m = p.compact()
check("own provider first (b)", m == ["luna"], (s, m)); p.close()
p = Pig("pa/expensive"); p.chat(); bad.add("haiku"); s, m = p.compact()
check("falls to the next", s == "summary by luna" and "expensive" not in m, (s, m))
p.chat(); bad.add("luna"); s, m = p.compact()
check("both fail: cancelled, session model unused", s is None and "expensive" not in m and "luna" in m and any("no configured" in n for n in p.notes), (s, m, p.notes)); p.close()
p = Pig("pa/expensive", config="{oops"); p.chat(); s, m = p.compact()
check("broken config: cancelled", s is None and m == [], (s, m)); p.close()
p = Pig("pa/expensive", config=None); p.chat(); s, m = p.compact()
check("no config: PiG's own", s is not None and set(m) == {"expensive"}, (s, m)); p.close()
p = Pig("pb/other"); p.chat(1_000_000); s, m = p.compact()
check("too large for luna: not sent there", m == ["haiku"], (s, m)); p.close()
p = Pig("pa/expensive"); p.chat(); usage["tokens"] = 250000; sent.clear(); p.send(type="prompt", message="third " + "y " * 300)
e = p.until(lambda e: e.get("type") == "compaction_end")
check("automatic", e["reason"] == "threshold" and e.get("result", {}).get("summary") == "summary by haiku", e); p.close()
p = Pig("pa/expensive"); p.chat(); slow.add("haiku"); sent.clear(); p.send(type="compact"); time.sleep(1.5); t = time.time()
p.send(type="abort"); e = p.until(lambda e: e.get("type") == "compaction_end")
check("abort: stops at once, tries nothing else", e["aborted"] and time.time() - t < 2 and [m for m, _ in sent] == ["haiku"], (e, time.time() - t, [m for m, _ in sent])); p.close()

# Overrides on models that an extension registers, as pig-claude-bridge does.
ext_file = WORK / "ext-provider.mjs"
pe = provider(("session", 1000000), ("small", 1000000), ("wide", 1000000))
ext_file.write_text(f"export default (pi) => pi.registerProvider('pe', {json.dumps(pe)});")
settings, models = json.loads((agent / "settings.json").read_text()), json.loads((agent / "models.json").read_text())
def overrides(model=None, compaction=None):
    (agent / "models.json").write_text(json.dumps({"providers": {**models["providers"], **({"pe": {"modelOverrides": model}} if model else {})}}))
    (agent / "settings.json").write_text(json.dumps({**settings, "compaction": {"enabled": True, "keepRecentTokens": 50, "reserveTokens": 16384, **({"modelOverrides": compaction} if compaction else {})}}))
both = '{"models":["pe/small","pe/wide"]}'
def auto(tokens):
    p = Pig("pe/session", config=both, more=[ext_file]); p.chat(); usage["tokens"] = tokens; p.ask("third " + "y " * 300)
    p.send(type="get_state"); started = []
    p.until(lambda e: started.append(e) if e.get("type") == "compaction_end" else e.get("command") == "get_state")
    time.sleep(1); p.send(type="get_state")
    p.until(lambda e: started.append(e) if e.get("type") == "compaction_end" else e.get("command") == "get_state")
    p.close(); return len(started) > 0 or any("summary by small" in raw for _, raw in sent) or "small" in [m for m, _ in sent]

overrides(); check("no override: 250k of 1M does not compact", not auto(250000))
overrides({"session": {"contextWindow": 200000}}); check("models.json contextWindow of the session model", auto(250000))
overrides(None, {"pe/session": {"reserveTokens": 800000}}); check("compaction.modelOverrides of the session model", auto(250000))
overrides({"small": {"contextWindow": 20000}, "wide": {"maxTokens": 5000}})
p = Pig("pe/session", config=both, more=[ext_file]); p.chat(100000); s, m = p.compact()
check("models.json contextWindow of the summary model", m == ["wide"], (s, m))
body = json.loads(sent[-1][1]); limit = body.get("max_completion_tokens", body.get("max_tokens"))
check("models.json maxTokens of the summary model", limit == 5000, limit); p.close(); overrides()

if os.environ.get("FENCE"):
    for name, ext in (("custom", True),):
        p = Pig("pa/expensive", ext=ext, fence=True); p.ask("hello " + "word " * 100)
        r = p.reply(p.send(type="bash", command=f"echo {SECRET}")); assert SECRET in json.dumps(r)
        p.ask("again " + "x " * 300); chat = any(SECRET in raw for _, raw in sent); p.compact()
        check(f"secret from !cmd hidden: chat", not chat)
        check(f"secret from !cmd hidden: {name} compaction", sent and not any(SECRET in raw for _, raw in sent)); p.close()
print("work in", WORK); raise SystemExit(bool(fails))
