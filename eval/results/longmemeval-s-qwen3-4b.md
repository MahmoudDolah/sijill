| Benchmark | Model | Ablation | n | Accuracy | Memory calls | Memory result tokens | Total tokens | Latency p50 (s) | Latency p95 (s) |
|---|---|---|---|---|---|---|---|---|---|
| longmemeval-s | qwen3-4b | A0 | 60 | 33.3% | – | – | 8796 | 15.1 | 24.7 |
| longmemeval-s | qwen3-4b | A1 | 60 | 31.7% | 2.5 | 1044 | 8797 | 6.0 | 19.1 |
| longmemeval-s | qwen3-4b | A2 | 60 | 31.7% | 2.5 | 1105 | 8683 | 4.4 | 19.4 |
| longmemeval-s | qwen3-4b | A3 | 59 (1 err) | 28.8% | 2.7 | 1211 | 9755 | 6.7 | 19.0 |

| Question type | A0 | A1 | A2 | A3 |
|---|---|---|---|---|
| knowledge-update | 10.0% | 20.0% | 20.0% | 10.0% |
| multi-session | 40.0% | 10.0% | 10.0% | 10.0% |
| single-session-assistant | 30.0% | 50.0% | 50.0% | 40.0% |
| single-session-preference | 20.0% | 20.0% | 20.0% | 20.0% |
| single-session-user | 60.0% | 50.0% | 40.0% | 40.0% |
| temporal-reasoning | 40.0% | 40.0% | 50.0% | 55.6% |
