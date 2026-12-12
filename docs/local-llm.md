# Running Sijill with a local model

Sijill sits between your chat client and your model server as an OpenAI-compatible proxy. The client talks to Sijill instead of the model server. Sijill records every turn in a SQLite log and gives the model four read-only memory tools. The model can call them in a loop before it answers.

```
client  ──►  sijill serve (127.0.0.1:8787)  ──►  model server (127.0.0.1:8080)
                    │
                    └── ~/.local/share/sijill/sijill.db
```

This guide covers building Sijill, running it in front of llama.cpp, configuring it, and checking that memory works. The behavior it describes is specified in [`spec/SPEC.md`](../spec/SPEC.md) (§8.1 for the proxy, §12 for the config).

## What you need

- **Go** (the version in `go.mod`), to build the binary. It is pure Go with no cgo, so it needs no C toolchain.
- **A model server with an OpenAI-compatible `/v1/chat/completions` endpoint that supports tool calls.** The memory tools are ordinary function tools, so a server or chat template that ignores `tools` gives the model no memory. llama.cpp is the server the project tests against; the [other servers](#other-model-servers) should work but are untested.
- **A model that calls tools reliably.** The evaluation so far used Qwen3-4B and Qwen3-8B, Q4_K_M quantization, on an 8 GB GPU. See [what to expect](#what-to-expect) before picking a very small model.

## 1. Build

```bash
make build
```

This writes `bin/sijill`.

## 2. Start the model server

With the llama.cpp server image, for a GPU that Vulkan supports:

```bash
docker run -d --rm --name llm --device /dev/dri \
  -v /path/to/models:/models:ro -p 127.0.0.1:8080:8080 \
  ghcr.io/ggml-org/llama.cpp:server-vulkan \
  -m /models/Qwen3-8B-Q4_K_M.gguf --host 0.0.0.0 --port 8080 \
  -c 16384 -np 1 -ngl 99 -fa on -ctk q8_0 -ctv q8_0 \
  --jinja --chat-template-kwargs '{"enable_thinking":false}' \
  --alias qwen3-8b
```

The flags that matter for Sijill:

| Flag | Why |
|---|---|
| `--jinja` | Uses the model's own chat template. Without it llama.cpp does not handle `tools`, and the model never sees the memory tools. |
| `--chat-template-kwargs '{"enable_thinking":false}'` | Turns off Qwen3's thinking mode. Thinking spends the context window and the latency budget before any tool call. Drop it for models that don't have a thinking mode. |
| `-c 16384` | Context size. Memory tool results go into the context, up to `proxy.budget.max_result_tokens` (12,000 by default) per turn, on top of the conversation. Keep the two in step: see [budgets](#budgets-and-context-size). |
| `-ctk q8_0 -ctv q8_0` | Quantizes the KV cache, so a 16k context fits next to an 8B model in 8 GB. |
| `--alias qwen3-8b` | The model name clients send and Sijill's summarizer uses. |

For CPU only, use the `server` image instead of `server-vulkan`, drop `--device /dev/dri`, and set `-ngl 0`. For NVIDIA, use `server-cuda` with `--gpus all`.

Check it answers before going on:

```bash
curl -s http://127.0.0.1:8080/v1/models
```

## 3. Start Sijill

```bash
bin/sijill serve
```

With no config file, Sijill listens on `127.0.0.1:8787` and forwards to `http://127.0.0.1:8080/v1`, which matches the server above. It logs `store open` with the store's path. The admin API listens separately on `127.0.0.1:8788`.

```bash
curl -s http://127.0.0.1:8788/sijill/v1/health
```

`store: true` means memory is available. `serve` creates the store on first start; `bin/sijill doctor` then checks it (FTS5 and JSON support, schema version, integrity, projection status). If the store can't be opened, Sijill still forwards every request as a plain proxy without memory (it "fails open") and logs `memory unavailable`.

## 4. Point your client at Sijill

Change the client's base URL from the model server to Sijill: `http://127.0.0.1:8787/v1`. Nothing else changes. Sijill passes the `Authorization` header through to the model server without logging or storing it.

```bash
curl -s http://127.0.0.1:8787/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model": "qwen3-8b", "messages": [{"role": "user", "content": "My cat is called Pistachio."}]}'
```

Only `POST /v1/chat/completions` gets memory, streamed or not. `GET /v1/models` and everything else under `/v1/` pass through unrecorded.

### Sessions

Sijill groups turns into sessions. Each request is matched to the session whose stored messages are the longest prefix of the request's messages, so a client that resends the whole conversation each turn (as chat clients do) is followed without any setup.

Prefix matching breaks when the client changes earlier messages between turns. The usual cause is a system prompt containing the current time or other changing text: each turn then looks like a new session. For such clients, send a stable session id in a header:

```
X-Sijill-Session: my-project-chat-1
```

The id may use letters, digits, `_`, `.`, `:` and `-`, up to 128 characters; Sijill ignores any other value and logs a warning. A valid header always wins over prefix matching.

The question in the current request is never visible to the memory tools during that request, so the model can't "remember" the question it is answering. It's recorded once the turn ends.

## 5. Check that memory works

Start a new conversation (or a new `X-Sijill-Session`) and ask about something from an earlier one:

```bash
curl -si http://127.0.0.1:8787/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model": "qwen3-8b", "messages": [{"role": "user", "content": "What did I tell you my cat is called in an earlier conversation?"}]}' \
  | grep -i '^x-sijill-memory'
```

A non-streamed response carries `X-Sijill-Memory-Calls` (memory tool calls made this turn) and `X-Sijill-Memory-Result-Tokens`. If calls is 0, the model answered without looking: see [troubleshooting](#troubleshooting).

The wording matters with small models. With Qwen3-4B, "What is my cat called?" got no memory calls and the answer "I don't have information about your cat's name". The question above, which says the answer is in an earlier conversation, got two calls and the right answer.

You can run the same tools yourself against the store:

```bash
bin/sijill describe
bin/sijill search pistachio
bin/sijill query "SELECT session_id, title, started_at FROM v_sessions ORDER BY started_at DESC LIMIT 5"
```

Each takes `--json` to print the exact result the model would get.

## Configuration

Sijill reads `~/.config/sijill/sijill.yaml` if it exists. `--config <file>` or `SIJILL_CONFIG=<file>` names another file, which must then exist. Unknown keys are errors, so a typo doesn't fall back to a default silently.

Every key can also be set by an environment variable: `SIJILL_` plus the key path in upper case, joined by underscores. `proxy.upstream` is `SIJILL_PROXY_UPSTREAM`, and `proxy.budget.max_calls` is `SIJILL_PROXY_BUDGET_MAX_CALLS`. Environment variables win over the file.

The full file with its defaults:

```yaml
store:
  path: ~/.local/share/sijill/sijill.db
proxy:
  listen: 127.0.0.1:8787
  upstream: http://127.0.0.1:8080/v1
  inject_tools: true
  inject_l0: true
  l0_max_tokens: 800
  budget: {max_calls: 8, max_result_tokens: 12000, max_seconds: 10}
  queue_size: 1024
admin:
  listen: 127.0.0.1:8788
projector:
  enabled: true
  summaries:
    enabled: false
    endpoint: http://127.0.0.1:8080/v1
    model: ""
    idle_minutes: 15
scrub:
  extra_patterns: []
telemetry:
  otlp_endpoint: ""
```

| Key | Meaning |
|---|---|
| `store.path` | The SQLite store. The CLI commands use the same path, from `SIJILL_STORE_PATH` or `--db`. |
| `proxy.listen` | Where clients connect. Keep it on loopback unless you've put something in front of it: anyone who can reach it can read the memory through the model. |
| `proxy.upstream` | The model server's base URL, ending in `/v1`. |
| `proxy.inject_tools` | Add the four memory tools to each chat request. Off means recording only. |
| `proxy.inject_l0` | Add a `<sijill_memory>` block to the system prompt: known facts (from notes and projects) and a short note that the memory tools exist. |
| `proxy.l0_max_tokens` | Size cap for that block. |
| `proxy.budget.max_calls` | Memory tool calls per turn. After that the model must answer. |
| `proxy.budget.max_result_tokens` | Total tool-result tokens per turn. |
| `proxy.budget.max_seconds` | Wall-clock time per turn spent in memory tools. |
| `proxy.queue_size` | Pending writes held in memory. When the queue is full, writes are dropped and counted (`dropped_writes` in health) rather than slowing the client. |
| `admin.listen` | The admin API (`/sijill/v1/health`, ingest). Loopback by default. |
| `projector.enabled` | Run the projector, which derives session titles, entities and L0 facts from the log. |
| `projector.summaries.*` | Model-written session summaries: see below. |
| `scrub.extra_patterns` | Extra regular expressions for secrets to remove before anything is written, on top of the built-in ones. |
| `telemetry.otlp_endpoint` | Reserved for OpenTelemetry export, which isn't implemented yet. |

### Budgets and context size

All tool results go into the model's context, on top of the conversation, the tool definitions and the answer. The budget is counted with Sijill's own token estimate, which runs low against Qwen's tokenizer, and it doesn't know the server's context size. In the eval, the default 12,000 with a 16k context overflowed 4 times in about 900 runs. Leave headroom: a result budget of about half the context is a reasonable start, so 8,000 for 16k and 4,000 for 8k. If a turn overflows, the model server returns an error that Sijill passes back to the client.

Small models sometimes keep calling tools without making progress, so `max_calls` also bounds latency: each call is another model round.

### Session summaries

With summaries on, the projector asks a model for a short title and summary of each session once it's been idle for `idle_minutes` (at least 1) or has ended. They appear in `memory_describe`'s recent sessions and in `v_sessions`, so the model can pick the right session without searching. The model's title replaces the default one, which is the session's first message.

```yaml
projector:
  summaries:
    enabled: true
    endpoint: http://127.0.0.1:8080/v1
    model: qwen3-8b
```

`model` is required, and must be a name the endpoint knows (the `--alias` above). The endpoint can be the same server you chat with. Summaries run in the background and never block chat, but on a single local GPU they compete with it for the model: on an 8 GB card a 4B model takes about a second for a short session and several for a long one. Summaries are cached by content, so rebuilding them with the same prompt and model makes no model calls. A failed summary is retried after 10 minutes.

To build summaries for an existing store, run the projector once:

```bash
bin/sijill project --config ~/.config/sijill/sijill.yaml
```

## Importing existing history

Claude Code transcripts can be loaded into the store, so the model can search work done before Sijill was running. The importer only reads the transcripts; it never changes or moves them. Start with a dry run, which reports counts and skipped record types without writing:

```bash
bin/sijill import claude-code --dry-run
bin/sijill import claude-code
```

With no path it reads `~/.claude/projects/`. Importing twice is safe: events already imported are skipped.

## Other model servers

These have OpenAI-compatible endpoints with tool calls. The project hasn't tested them, so check that tool calls work (step 5) before relying on one.

| Server | `proxy.upstream` | Notes |
|---|---|---|
| llama.cpp | `http://127.0.0.1:8080/v1` | Tested. Needs `--jinja`. |
| Ollama | `http://127.0.0.1:11434/v1` | Use a model whose template supports tools. Ollama's default context is small; raise it for the model, or lower the budget. |
| LM Studio | `http://127.0.0.1:1234/v1` | Use a model that LM Studio marks as supporting tool use. |
| vLLM | `http://127.0.0.1:8000/v1` | Start it with `--enable-auto-tool-choice` and the `--tool-call-parser` for your model family. |

## What to expect

These are early numbers from [`eval/results/`](../eval/results/README.md): 60 LongMemEval-S questions and 53 questions about the author's own coding sessions, with Qwen3 Q4_K_M models on llama.cpp and the settings above.

- **Memory helps, mostly the 8B model.** On LongMemEval, 8B went from 17% correct with the newest history stuffed into its context to 30% with the memory tools. 4B went from 17% to 25%, which is within noise on 60 questions.
- **It's faster.** Median latency was 1.5–5× lower than putting history in the context, because the model reads a few relevant events instead of 16k tokens.
- **Small models don't always look.** Neither model called the tools for questions about the user's preferences ("what would I like…"); they gave generic advice instead. As in [step 5](#5-check-that-memory-works), questions that point at past conversations work better.
- **4B struggles with SQL.** It often wrote `memory_query` SQL against views that don't exist until it ran out of calls.
- **One session at a time.** On questions whose answer is spread over several sessions, both models found one session and stopped.
- **Summaries didn't help yet.** Turning on session summaries made no measurable difference in these runs.

An 8B model is a better starting point than a 4B one.

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| `X-Sijill-Memory-Calls` is missing | The tools weren't injected. Check `inject_tools`, that the client didn't set `tool_choice: "none"` or force a function, and that no client tool is named `memory_*`. |
| `X-Sijill-Memory-Calls: 0` on every turn | The model doesn't see or use tools. With llama.cpp, check `--jinja`. Try a prompt that asks it to check memory. |
| Model server error: failed to parse tool call arguments | The model wrote a tool call with malformed JSON, usually a long SQL query, and llama.cpp rejected it. Sijill passes the error back to the client. This is a model limit; it happened a handful of times in about 1,000 eval runs. |
| Context-length error from the model server | Lower `proxy.budget.max_result_tokens`, or raise the server's context size. See [budgets](#budgets-and-context-size). |
| Every turn starts a new session | The client changes its system prompt between turns. Send `X-Sijill-Session`. |
| Health shows `store: false` | The store couldn't be opened. The `serve` log says why; `bin/sijill doctor` checks the file. |
| `dropped_writes` above 0 in health | The write queue filled up. Raise `proxy.queue_size`, or check the disk. |

`serve` logs warnings and errors (upstream failures, dropped writes, ignored headers) to stderr. It never logs request or response content.

## Not there yet

- `sijill redact` (removing events from the store) is specified but not implemented.
- OpenTelemetry export is specified but not implemented.
- The MCP server, for clients that take MCP tools instead of going through a proxy, is planned for v0.2.
- The proxy speaks the Chat Completions API only, not the Responses API or Anthropic's Messages API.
