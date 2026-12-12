| Benchmark | Model | Ablation | n | Accuracy | Memory calls | Memory result tokens | Total tokens | Latency p50 (s) | Latency p95 (s) |
|---|---|---|---|---|---|---|---|---|---|
| longmemeval-s | qwen3-8b | A0 | 60 | 16.7% | – | – | 8805 | 23.0 | 38.0 |
| longmemeval-s | qwen3-8b | A1 | 60 | 30.0% | 2.0 | 1652 | 9270 | 9.3 | 38.0 |
| longmemeval-s | qwen3-8b | A2 | 57 (3 err) | 28.1% | 1.8 | 1396 | 8429 | 6.6 | 37.5 |
| longmemeval-s | qwen3-8b | A3 | 60 | 25.0% | 2.5 | 2463 | 14190 | 14.9 | 44.6 |
| longmemeval-s | qwen3-8b | A4 | 59 (2 err) | 27.1% | 2.3 | 2671 | 13431 | 15.5 | 33.4 |

| Question type | A0 | A1 | A2 | A3 | A4 |
|---|---|---|---|---|---|
| knowledge-update | 10.0% | 30.0% | 20.0% | 20.0% | 30.0% |
| multi-session | 10.0% | 10.0% | 11.1% | 10.0% | 10.0% |
| single-session-assistant | 40.0% | 50.0% | 40.0% | 50.0% | 50.0% |
| single-session-preference | 10.0% | 0.0% | 0.0% | 10.0% | 10.0% |
| single-session-user | 20.0% | 50.0% | 50.0% | 30.0% | 30.0% |
| temporal-reasoning | 10.0% | 40.0% | 50.0% | 30.0% | 33.3% |
