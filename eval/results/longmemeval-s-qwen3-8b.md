| Benchmark | Model | Ablation | n | Accuracy | Memory calls | Memory result tokens | Total tokens | Latency p50 (s) | Latency p95 (s) |
|---|---|---|---|---|---|---|---|---|---|
| longmemeval-s | qwen3-8b | A0 | 60 | 33.3% | – | – | 8805 | 23.0 | 38.0 |
| longmemeval-s | qwen3-8b | A1 | 60 | 38.3% | 2.0 | 1652 | 9270 | 9.3 | 38.0 |
| longmemeval-s | qwen3-8b | A2 | 57 (3 err) | 33.3% | 1.8 | 1396 | 8429 | 6.6 | 37.5 |
| longmemeval-s | qwen3-8b | A3 | 60 | 28.3% | 2.5 | 2463 | 14190 | 14.9 | 44.6 |

| Question type | A0 | A1 | A2 | A3 |
|---|---|---|---|---|
| knowledge-update | 20.0% | 30.0% | 20.0% | 20.0% |
| multi-session | 20.0% | 10.0% | 11.1% | 10.0% |
| single-session-assistant | 40.0% | 60.0% | 40.0% | 50.0% |
| single-session-preference | 40.0% | 30.0% | 20.0% | 30.0% |
| single-session-user | 30.0% | 60.0% | 50.0% | 30.0% |
| temporal-reasoning | 50.0% | 40.0% | 62.5% | 30.0% |
