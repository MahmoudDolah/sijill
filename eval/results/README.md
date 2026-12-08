# First results (M7)

These are the first numbers from the harness: ablations A0–A3 (SPEC §14.2) on two small open models. They are a baseline to measure later changes against, not a claim that memory helps. With these models and this sample size, it mostly does not yet.

## Setup

- **Models:** Qwen3-4B and Qwen3-8B, Q4_K_M GGUFs from the official Qwen repos, served by llama.cpp (`server-vulkan` image) on one 8 GB AMD RX 6600.
  - Thinking is off (`enable_thinking: false`).
  - Context 16,384 tokens, KV cache q8_0, temperature 0, at most 512 answer tokens.
- **Memory budgets per turn:** 8 calls, 12,000 result tokens, 10 s.
- **LongMemEval-S:** a stratified subset of 10 questions per question type, seed 0, so 60 questions. Each question runs against a fresh store holding only its own history (about 48 sessions).
- **Dogfood:** 53 questions about 10 of the author's own coding-agent sessions (1,667 events). The questions and per-question results are private; only the aggregates below are published.
- **Judge:** Qwen3-8B, using LongMemEval's per-type rules (paraphrased prompts). These results are **unofficial**: the official judge is GPT-4o, and a small local judge is noisier.
- **Provenance:** spec version `0.1.0-draft`, git SHA `cc5c3c7`. The LongMemEval 4B run used `4a4ec97`, which differs only in `eval/README.md`.

## Reproducing

```bash
make -C eval ablate MODEL=qwen3-4b GGUF=/path/Qwen3-4B-Q4_K_M.gguf \
    JUDGE=qwen3-8b JUDGE_GGUF=/path/Qwen3-8B-Q4_K_M.gguf \
    DATA=/path/longmemeval_s_cleaned.json
```

Each LongMemEval model takes about an hour on this GPU: 240 runs, then judging.

## LongMemEval-S, 60 questions

Full records: `longmemeval-s-qwen3-4b.jsonl` and `longmemeval-s-qwen3-8b.jsonl`. The tables with token and latency columns are in the `.md` files next to them.

| Ablation | 4B accuracy | 8B accuracy | 8B memory calls | 8B total tokens | 8B latency p50 |
|---|---|---|---|---|---|
| A0: no memory, newest history that fits | 33.3% | 33.3% | – | 8,805 | 23.0 s |
| A1: memory tools | 31.7% | **38.3%** | 2.0 | 9,270 | 9.3 s |
| A2: + projector (L1) | 31.7% | 33.3% (3 errors) | 1.8 | 8,429 | 6.6 s |
| A3: + L0 injection | 28.8% (1 error) | 28.3% | 2.5 | 14,190 | 14.9 s |

By question type, 8B:

| Question type | A0 | A1 | A2 | A3 |
|---|---|---|---|---|
| knowledge-update | 20% | 30% | 20% | 20% |
| multi-session | 20% | 10% | 11% | 10% |
| single-session-assistant | 40% | 60% | 40% | 50% |
| single-session-preference | 40% | 30% | 20% | 30% |
| single-session-user | 30% | 60% | 50% | 30% |
| temporal-reasoning | 50% | 40% | 62% | 30% |

## Dogfood, 53 questions (aggregates only)

| Ablation | 4B accuracy | 8B accuracy | 8B memory calls | 8B total tokens | 8B latency p50 |
|---|---|---|---|---|---|
| A0 | 24.5% | 17.0% | – | 14,383 | 40.9 s |
| A1 | 28.8% (1 error) | 20.8% | 2.0 | 6,961 | 8.0 s |
| A2 | 28.3% | 18.9% | 2.1 | 6,787 | 7.2 s |
| A3 | 18.9% | 25.0% (1 error) | 2.8 | 14,228 | 14.7 s |

**Question types:** fact 22, debugging 11, decision 10, temporal 4, abstention 4, multi-session 2. Every ablation gets all 4 abstention questions right on both models. Debugging questions show the clearest gain from memory: A0 scores 0% (4B) and 18% (8B), and the memory ablations score 18–30%.

## What we learned

1. **Memory saves context rather than buying accuracy, so far.**
   - With tools, median latency is 1.5–5× lower than with A0, and dogfood prompts are up to half the size.
   - Accuracy is within noise of A0. One question is 1.7 points of the total, and 10 points of a type.
   - The only clear gains are on 8B LongMemEval A1 (+5 points), and on dogfood debugging questions.
2. **Multi-session questions get worse with tools.** On 4B LongMemEval they fall from 40% (A0) to 10%. The model makes 2–3 searches, finds one session and answers from it. Putting evidence together across sessions is where small models need help most: summaries (M8) or a better search plan.
3. **A3 does not help on LongMemEval.**
   - That benchmark has no notes, so A3 adds only the two-line memory note, and that note makes the 8B model use more tools: 2.5 calls instead of 1.8, and 14k tokens instead of 8k.
   - On LongMemEval it is the worst ablation for both models.
   - On dogfood it is the best ablation for 8B and the worst for 4B. That is not a consistent effect.
   - The wording of the note is worth testing.
4. **Errors (6 of 904 records).** They count as failures and are left out of the accuracy above.
   - **Context overflow (4).** Results within the 12,000-token budget, plus the prompt and tool definitions, exceeded the 16k context: 16.8k–23.9k actual tokens. The budget is counted with sijill's token estimate, which runs low against Qwen's tokenizer, and it does not depend on the upstream context size. A follow-up should make the result budget a fraction of the model's context, and leave headroom for estimation error.
   - **Malformed tool-call JSON (2).** Twice, a model wrote a `memory_query` argument with an unterminated SQL string. llama.cpp answered with HTTP 500 instead of returning the text, and the proxy passed the error through. No retry from sijill can fix this; it is a model and server limit.
5. **Wrong-session retrieval.** In the misses we spot-checked, the model searched with the question's wording and got a similar-sounding but wrong session. The scent index (L1 titles, entities) did not move accuracy (A2 against A1). Retrieval quality, not tool access, is the next thing to measure.

## Caveats

- 60 and 53 questions, one seed, temperature 0: treat differences under about 10 points as noise.
- The judge is an 8B model, and the 8B runs judge themselves.
- A0 sees only the newest history that fits 16k tokens. That is about an eighth of a LongMemEval-S history, so A0 is a weak baseline on purpose: it is what a small local model would get without memory.
