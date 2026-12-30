# Running Sijill with a local model

Sijill sits between your chat client and your model server as an OpenAI-compatible proxy. The client talks to Sijill instead of the model server. Sijill records every turn in a SQLite log and gives the model four read-only memory tools. The model can call them in a loop before it answers.

```
client  ──►  sijill serve (127.0.0.1:8787)  ──►  model server (127.0.0.1:8080)
                    │
                    └── ~/.local/share/sijill/sijill.db
```

The four tools:

| Tool | What the model uses it for |
|---|---|
| `memory_describe` | An overview: how much is stored, recent sessions with their titles, known facts, and the SQL views it can query. |
| `memory_search` | Full-text search over past messages, tool calls and results. Returns snippets with event ids. |
| `memory_read` | Reads whole events by id, or a window of events around one, after a search hit. |
| `memory_query` | One read-only SQL `SELECT` over the memory views, for counts, filters and "latest value of X" questions. |

None of them can write. The model can't change or delete what's stored.

This guide covers building Sijill, running it in front of llama.cpp, configuring it, and checking that memory works. The behavior it describes is specified in [`spec/SPEC.md`](../spec/SPEC.md) (§8.1 for the proxy, §12 for the config).

## What you need

- **The `sijill` binary**: a [release archive](#1-get-the-binary), or Go (the version in `go.mod`) to build it. It is pure Go with no cgo, so building needs no C toolchain.
- **A model server with an OpenAI-compatible `/v1/chat/completions` endpoint that supports tool calls.** The memory tools are ordinary function tools, so a server or chat template that ignores `tools` gives the model no memory. llama.cpp is the server the project tests against; the [other servers](#other-model-servers) should work but are untested.
- **A model that calls tools reliably.** The evaluation so far used Qwen3-4B and Qwen3-8B, Q4_K_M quantization, on an 8 GB GPU. See [what to expect](#what-to-expect) before picking a very small model.

## 1. Get the binary

**From a release.** Each release has an archive per platform (Linux, macOS and Windows; amd64 and arm64) holding the `sijill` binary, this project's README, CHANGELOG and `SKILL.md`, plus a `SHA256SUMS` file. Check the download, unpack it, and put `sijill` somewhere on your `PATH`; the commands below write it as `bin/sijill`.

```bash
sha256sum --check --ignore-missing SHA256SUMS
tar -xzf sijill_<version>_linux_amd64.tar.gz
```

**From source.**

```bash
make build
```

This writes `bin/sijill`. `make dist` builds the release archives into `dist/`; they are byte-identical to the published ones when built from the same tag with the toolchain in `go.mod`.

**As a container.** The image runs `sijill serve` with the store in the `/data` volume. Inside the container both listeners bind `0.0.0.0`, so publish the ports on `127.0.0.1` only: the admin port can write to and redact the log.

```bash
docker run -d --name sijill -v sijill-data:/data \
  -p 127.0.0.1:8787:8787 -p 127.0.0.1:8788:8788 \
  -e SIJILL_PROXY_UPSTREAM=http://host.docker.internal:8080/v1 \
  --add-host host.docker.internal:host-gateway \
  ghcr.io/mahmouddolah/sijill:<version>
```

Other commands run the same way: `docker exec sijill sijill doctor`.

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

From Python, with the `openai` package:

```python
from openai import OpenAI

client = OpenAI(base_url="http://127.0.0.1:8787/v1", api_key="unused")
reply = client.chat.completions.create(
    model="qwen3-8b",
    messages=[{"role": "user", "content": "My cat is called Pistachio."}],
)
print(reply.choices[0].message.content)
```

Clients that insist on an API key can send any value when the model server doesn't check one, as llama.cpp doesn't unless started with `--api-key`. If yours does check, the client's key goes through Sijill unchanged.

Only `POST /v1/chat/completions` gets memory, streamed or not. `GET /v1/models` and everything else under `/v1/` pass through unrecorded. Memory tool calls happen inside Sijill: the client only sees the final answer, never the tool calls.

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

A non-streamed response carries `X-Sijill-Memory-Calls` (memory tool calls made this turn) and `X-Sijill-Memory-Result-Tokens`. A streamed response doesn't, because its headers go out before the tool calls happen. If calls is 0, the model answered without looking: see [troubleshooting](#troubleshooting).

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

Every key can also be set by an environment variable: `SIJILL_` plus the key path in upper case, joined by underscores. `proxy.upstream` is `SIJILL_PROXY_UPSTREAM`, and `proxy.budget.max_calls` is `SIJILL_PROXY_BUDGET_MAX_CALLS`. A list, such as `scrub.extra_patterns` (`SIJILL_SCRUB_EXTRA_PATTERNS`), takes a YAML list (`["a", "b"]`) or one item per line. Commas don't separate items, since a pattern can contain one. Environment variables win over the file. A `SIJILL_` variable that matches no key is ignored, and `serve` logs a warning naming it.

To see what Sijill will actually use, and where each value comes from:

```bash
bin/sijill config check            # add --config <file> to check another file, --json for a script
```

It lists every key with its value and source (default, file, or the environment variable), and ends with `config check: ok`, or exits with status 1 and lists the invalid values and unknown variables. The admin token is shown only as set or not set.

`serve` and the CLI commands read the same config, so they open the same store. The store path is, in order: `SIJILL_STORE_PATH`, `store.path` from the file, `$XDG_DATA_HOME/sijill/sijill.db`, then `~/.local/share/sijill/sijill.db`. Each CLI command's `--db` flag overrides all of these.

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
  allowed_hosts: []
admin:
  listen: 127.0.0.1:8788
  allowed_hosts: []
  token: ""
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
| `store.path` | The SQLite store. Unset, it's under `$XDG_DATA_HOME` if that's set, else `~/.local/share`. |
| `proxy.listen` | Where clients connect. Keep it on loopback unless you've put something in front of it: anyone who can reach it can read the memory through the model. |
| `proxy.upstream` | The model server's base URL, ending in `/v1`. |
| `proxy.inject_tools` | Add the four memory tools to each chat request. Off means recording only. |
| `proxy.inject_l0` | Add a `<sijill_memory>` block to the system prompt: a short note that the memory tools exist, and any known facts. Facts come from notes, which the proxy never creates: see [adding notes](#adding-notes). |
| `proxy.l0_max_tokens` | Size cap for that block. |
| `proxy.budget.max_calls` | Memory tool calls per turn. After that the model must answer. |
| `proxy.budget.max_result_tokens` | Total tool-result tokens per turn. |
| `proxy.budget.max_seconds` | Wall-clock time per turn spent in memory tools. |
| `proxy.queue_size` | Turns waiting to be written, held in memory. When the queue is full, a turn's recording is dropped and counted (`dropped_writes` in health) rather than slowing the client. |
| `proxy.allowed_hosts` | Host names clients may use to reach the proxy, besides IP addresses, `localhost` and `*.localhost`. Needed only when a client connects by name, such as `host.docker.internal` from a container. Other names are refused, which stops web pages from reaching Sijill through DNS rebinding. |
| `admin.listen` | The admin API (`/sijill/v1/health`, ingest). Loopback by default. |
| `admin.allowed_hosts` | As `proxy.allowed_hosts`, for the admin port. |
| `admin.token` | When set, every admin request needs `Authorization: Bearer <token>`. Set it with `SIJILL_ADMIN_TOKEN` rather than in the file. Recommended when other users share the machine, since anything that can write to the admin port can add notes to every system prompt. |
| `projector.enabled` | Run the projector, which derives session titles, entities and L0 facts from the log. Summaries need it on too. |
| `projector.summaries.*` | Model-written session summaries: see below. |
| `scrub.extra_patterns` | Extra regular expressions (Go syntax) for secrets to remove before anything is written, on top of the built-in ones: see [privacy](#privacy-and-your-data). |
| `telemetry.otlp_endpoint` | Reserved for OpenTelemetry export, which isn't implemented yet. |

### Budgets and context size

All tool results go into the model's context, on top of the conversation, the tool definitions and the answer. A result that would take the turn past the budget is refused with a hint to ask for less, so the total stays within it. The budget is counted with Sijill's own token estimate, which runs low against Qwen's tokenizer, and it doesn't know the server's context size. In the eval, the default 12,000 with a 16k context overflowed 4 times in about 900 runs. Leave headroom: a result budget of about half the context is a reasonable start, so 8,000 for 16k and 4,000 for 8k. If a turn overflows, the model server returns an error that Sijill passes back to the client.

Small models sometimes keep calling tools without making progress, so `max_calls` also bounds latency: each call is another model round.

### Session summaries

With summaries on (and `projector.enabled`, the default), the projector asks a model for a short title and summary of each session once it's been idle for `idle_minutes` (at least 1) or has ended. They appear in `memory_describe`'s recent sessions and in `v_sessions`, so the model can pick the right session without searching. The model's title replaces the default one, which is the session's first message.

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

## Adding notes

A note is something you want the model to always know, such as "I use tabs, not spaces" or "the staging server is staging.example.com". Notes become L0 facts: the proxy puts them in the system prompt of every request (up to `proxy.l0_max_tokens`), so the model doesn't have to search for them.

The proxy doesn't create notes from chat: telling the model "remember this" only records that message. Add notes through the ingest API on the admin port:

```bash
curl -s http://127.0.0.1:8788/sijill/v1/events \
  -H 'Content-Type: application/json' \
  -d '{"events": [{"session_id": "notes", "ts": "2026-12-12T09:00:00Z", "actor": "user",
       "kind": "note", "content": "I use tabs, not spaces.", "source": {"adapter": "cli"}}]}'
```

With `admin.token` set, add `-H "Authorization: Bearer $SIJILL_ADMIN_TOKEN"`. The `Content-Type` header is required.

`ts` is when the note was made, in UTC. The projector picks the note up within a few seconds; `bin/sijill describe` then lists it under facts.

The same endpoint takes any events in the format in [`spec/schemas/event.schema.json`](../spec/schemas/event.schema.json), so it's also the way to load history from a tool there's no importer for. Give each event a unique `source.ref` and re-sending it is harmless: duplicates are skipped.

## Privacy and your data

Sijill keeps everything that goes through the proxy, word for word, so it's worth knowing what that means.

- **Where it is.** One SQLite file (plus its `-wal` and `-shm` files) at the store path. It isn't encrypted. Anyone who can read the file can read every conversation.
- **Secrets are removed before writing.** Matches are replaced with `[REDACTED:<type>]` before anything reaches the store. The built-in patterns cover private key blocks, AWS keys, Google API keys, GitHub and Slack tokens, Slack webhooks, Stripe live keys, OpenAI- and Anthropic-style `sk-` keys, JWTs, bearer tokens, and `password=`, `api_key:` and similar assignments. Add your own in the config, for example an internal ticket or badge format:

  ```yaml
  scrub:
    extra_patterns:
      - '\bACME-[0-9]{6}\b'
  ```

  These are replaced with `[REDACTED:custom_1]`, `custom_2` and so on, in list order. Scrubbing only applies to new writes; it doesn't change what's already stored.
- **Never stored:** the `Authorization` header. It's passed to the model server and nowhere else.
- **Nothing leaves your machine** except requests to your model server and, if you turn on summaries, to the summaries endpoint.
- **Deleting.** `sijill redact` clears the content of chosen events: by id, by session, or by time range. It can run while `serve` is running. It first lists what it would clear and asks before doing it:

  ```sh
  bin/sijill redact --session proxy:01JF… --dry-run          # list only
  bin/sijill redact --event 01JF… --event 01JG… --reason "pasted a key"
  bin/sijill redact --after 2026-12-01T00:00:00Z --before 2026-12-02T00:00:00Z --yes
  ```

  Selectors combine: `--session X --after T` clears that session's events from `T` on. The event ids, sessions and times stay, so search results and `memory_read` show `redacted: true` where something was removed; the text is gone from the store, the search index and anything derived from it (facts, titles, summaries). Redaction can't be undone.

  After a large redaction, `bin/sijill redact --vacuum` rebuilds the file so it shrinks; it needs free disk space about the size of the store. Copies and backups of the store file still hold the old content.

  Programs can do the same on the admin port: `POST /sijill/v1/redact` with `{"target": {"session_id": "…"}, "reason": "…", "dry_run": true}`.

## Running it day to day

**Logs.** `serve` logs to stderr: where it's listening and which store it opened at startup, then warnings and errors such as failed upstream requests, dropped writes and ignored headers. It never logs request or response content.

**As a service.** A systemd user unit, saved as `~/.config/systemd/user/sijill.service`:

```ini
[Unit]
Description=Sijill memory proxy

[Service]
ExecStart=%h/path/to/sijill/bin/sijill serve
Restart=on-failure

[Install]
WantedBy=default.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now sijill
journalctl --user -u sijill
```

`serve` shuts down cleanly on SIGTERM, which is what `systemctl stop` sends: it finishes in-flight requests and writes the queued events first (for up to 30 seconds).

**Upgrades.** After an upgrade, the first command that opens the store (`serve` or any CLI command) updates its schema if the new version needs it. Back up first: the update can't be undone.

**Growth.** Every message and tool call is stored, with a full-text index. A message longer than 32 KiB is stored whole, but only its start and end are indexed. `bin/sijill doctor` shows the event count.

**Backups.** Stop `serve`, then copy the store file and its `-wal` and `-shm` files if present. Copying while `serve` is running can give a broken copy. If you have the `sqlite3` command, `sqlite3 sijill.db ".backup backup.db"` makes a consistent copy without stopping it.

## Other model servers

These have OpenAI-compatible endpoints with tool calls. The project hasn't tested them, so check that tool calls work (step 5) before relying on one.

| Server | `proxy.upstream` | Notes |
|---|---|---|
| llama.cpp | `http://127.0.0.1:8080/v1` | Tested. Needs `--jinja`. |
| Ollama | `http://127.0.0.1:11434/v1` | Use a model whose template supports tools. Ollama's default context is small; raise it for the model, or lower the budget. |
| LM Studio | `http://127.0.0.1:1234/v1` | Use a model that LM Studio marks as supporting tool use. |
| vLLM | `http://127.0.0.1:8000/v1` | Start it with `--enable-auto-tool-choice` and the `--tool-call-parser` for your model family. |

## What to expect

These are early numbers from [`eval/results/`](../eval/results/README.md), with Qwen3 Q4_K_M models on llama.cpp and the settings above. The accuracy numbers are from 60 LongMemEval-S questions, re-run after a fix that stops the memory tools from finding the question being answered. That re-run's per-question records were lost, so only its totals are published. The points marked *earlier run* were measured before the fix.

- **Memory helps, mostly the 8B model.** With Sijill's default setup, 8B went from 17% correct with the newest history stuffed into its context to 36%. 4B went from 17% to 29%, which is within noise on 60 questions.
- **It's faster** (*earlier run*). Median latency with the memory tools alone was 1.5–5× lower than putting history in the context, because the model reads a few relevant events instead of 16k tokens.
- **Small models don't always look.** Questions about the user's preferences ("what would I like…") still score about 0. In the earlier run, neither model called the tools for them and gave generic advice instead. As in [step 5](#5-check-that-memory-works), questions that point at past conversations work better.
- **4B struggles with SQL** (*earlier run*). It often wrote `memory_query` SQL against views that don't exist until it ran out of calls.
- **One session at a time.** Questions whose answer is spread over several sessions are still weak: 8B got 2 of 10. The models tend to find one session and stop.
- **Summaries didn't help yet.** Turning on session summaries scored no better than the default setup.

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
| `403 cross-origin browser requests are not accepted` | A web page (or a browser extension) sent the request. Sijill only serves programs: call it from a backend, not from browser JavaScript. |
| `421 unrecognized Host header` | The client reached Sijill by a name other than an IP address or `localhost`. Add the name to `proxy.allowed_hosts` or `admin.allowed_hosts`. |
| `415 Content-Type must be application/json` on the admin port | Add `-H 'Content-Type: application/json'`. |
| `dropped_writes` above 0 in health | The write queue filled up. A dropped turn is recorded with the conversation's next request. Raise `proxy.queue_size`, or check the disk. |
| `divergences` in health rises with every turn | A client rewrites its history on each request (it edits, trims or re-formats earlier messages), so each turn replays the history and records it again. Send `X-Sijill-Session` and check what the client changes; the `serve` log names the session. |
| `failed_writes` above 0 in health | A turn could not be written (the `serve` log says why). It is recorded with the conversation's next request. |

`serve` logs warnings and errors (upstream failures, dropped writes, ignored headers) to stderr. It never logs request or response content.

## Not there yet

- OpenTelemetry export is specified but not implemented.
- The MCP server, for clients that take MCP tools instead of going through a proxy, is planned for v0.2.
- The proxy speaks the Chat Completions API only, not the Responses API or Anthropic's Messages API.
