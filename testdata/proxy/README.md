# Proxy fixtures

Responses recorded from real local runtimes, for the proxy tests. Request
bodies used `stream_options.include_usage`; the tool requests declared one
`memory_search` tool.

| Directory | Runtime | Model |
|---|---|---|
| `ollama/` | Ollama 0.30.10, OpenAI-compatible API | qwen3.5:latest (9.7B) |
| `llamacpp/` | llama.cpp server build 13043 (`ghcr.io/ggml-org/llama.cpp:server`), `--jinja` | Qwen2.5-0.5B-Instruct Q4_K_M |

- `plain.json`, `tool.json`: non-streaming answer and tool call.
- `stream-plain.sse`, `stream-reasoning.sse`: a streamed answer. The Ollama
  stream carries `reasoning` deltas, trimmed to the first five.
- `stream-tool.sse`: a streamed `memory_search` call. Ollama sends the call
  whole in one chunk; llama.cpp splits the arguments over several chunks.
- `stream-followup.sse`: the streamed answer after a tool result.
