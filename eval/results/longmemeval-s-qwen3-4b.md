| Benchmark | Model | Ablation | n | Accuracy | Memory calls | Memory result tokens | Total tokens | Latency p50 (s) | Latency p95 (s) |
|---|---|---|---|---|---|---|---|---|---|
| longmemeval-s | qwen3-4b | A0 | 60 | 16.7% | – | – | 8796 | 15.1 | 24.7 |
| longmemeval-s | qwen3-4b | A1 | 60 | 25.0% | 2.5 | 1044 | 8797 | 6.0 | 19.1 |
| longmemeval-s | qwen3-4b | A2 | 60 | 21.7% | 2.5 | 1105 | 8683 | 4.4 | 19.4 |
| longmemeval-s | qwen3-4b | A3 | 59 (1 err) | 23.7% | 2.7 | 1211 | 9755 | 6.7 | 19.0 |
| longmemeval-s | qwen3-4b | A4 | 58 (3 err) | 20.7% | 2.6 | 1389 | 9877 | 7.0 | 23.5 |

| Question type | A0 | A1 | A2 | A3 | A4 |
|---|---|---|---|---|---|
| knowledge-update | 10.0% | 20.0% | 20.0% | 10.0% | 0.0% |
| multi-session | 20.0% | 10.0% | 10.0% | 10.0% | 10.0% |
| single-session-assistant | 30.0% | 50.0% | 50.0% | 40.0% | 40.0% |
| single-session-preference | 0.0% | 0.0% | 0.0% | 10.0% | 10.0% |
| single-session-user | 30.0% | 40.0% | 30.0% | 30.0% | 30.0% |
| temporal-reasoning | 10.0% | 30.0% | 20.0% | 44.4% | 37.5% |
