# First results (M7)

These are the first numbers from the harness: ablations A0–A3 (SPEC §14.2) on two small open models. They are a baseline to measure later changes against. With the corrected judge (prompt version 2, below), memory tools beat the no-memory baseline in every comparison: by 13 points for 8B on LongMemEval and 8 for 4B. The 8B gain is close to significant on 60 questions; the 4B gain is not.

## Setup

- **Models:** Qwen3-4B and Qwen3-8B, Q4_K_M GGUFs from the official Qwen repos, served by llama.cpp (`server-vulkan` image) on one 8 GB AMD RX 6600.
  - Thinking is off (`enable_thinking: false`).
  - Context 16,384 tokens, KV cache q8_0, temperature 0, at most 512 answer tokens.
- **Memory budgets per turn:** 8 calls, 12,000 result tokens, 10 s.
- **LongMemEval-S:** a stratified subset of 10 questions per question type, seed 0, so 60 questions. Each question runs against a fresh store holding only its own history (about 48 sessions).
- **Dogfood:** 53 questions about 10 of the author's own coding-agent sessions (1,667 events). The questions and per-question results are private; only the aggregates below are published.
- **Judge:** Qwen3-8B, using LongMemEval's per-type rules (paraphrased prompts), judge prompt version 2. These results are **unofficial**: the official judge is GPT-4o, and a small local judge is noisier.
- **Re-judged:** every A0–A3 record was re-judged with prompt version 2 (see "The first judge was too lenient"). The answers themselves did not change; only the verdicts did. The 8B and dogfood files were re-judged on CPU and the 4B LongMemEval file on GPU, with the same judge model and quantization; the two disagreed on one of 240 verdicts (a generic preference answer).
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
| A0: no memory, newest history that fits | 16.7% | 16.7% | – | 8,805 | 23.0 s |
| A1: memory tools | **25.0%** | **30.0%** | 2.0 | 9,270 | 9.3 s |
| A2: + projector (L1) | 21.7% | 28.1% (3 errors) | 1.8 | 8,429 | 6.6 s |
| A3: + L0 injection | 23.7% (1 error) | 25.0% | 2.5 | 14,190 | 14.9 s |

Paired against A0, question by question (exact sign test, errors counted as wrong):

| | 4B: A0 right, ablation wrong | 4B: A0 wrong, ablation right | 4B p | 8B: A0 right, ablation wrong | 8B: A0 wrong, ablation right | 8B p |
|---|---|---|---|---|---|---|
| A1 | 2 | 7 | 0.18 | 3 | 11 | 0.057 |
| A2 | 3 | 6 | 0.51 | 4 | 10 | 0.18 |
| A3 | 3 | 7 | 0.34 | 4 | 9 | 0.27 |

By question type (8B / 4B):

| Question type | A0 | A1 | A2 | A3 |
|---|---|---|---|---|
| knowledge-update | 10 / 10% | 30 / 20% | 20 / 20% | 20 / 10% |
| multi-session | 10 / 20% | 10 / 10% | 11 / 10% | 10 / 10% |
| single-session-assistant | 40 / 30% | 50 / 50% | 40 / 50% | 50 / 40% |
| single-session-preference | 10 / 0% | 0 / 0% | 0 / 0% | 10 / 10% |
| single-session-user | 20 / 30% | 50 / 40% | 50 / 30% | 30 / 30% |
| temporal-reasoning | 10 / 10% | 40 / 30% | 50 / 20% | 30 / 44% |

## Dogfood, 53 questions (aggregates only)

| Ablation | 4B accuracy | 8B accuracy | 8B memory calls | 8B total tokens | 8B latency p50 |
|---|---|---|---|---|---|
| A0 | 18.9% | 11.3% | – | 14,383 | 40.9 s |
| A1 | 28.8% (1 error) | 20.8% | 2.0 | 6,961 | 8.0 s |
| A2 | 24.5% | 18.9% | 2.1 | 6,787 | 7.2 s |
| A3 | 17.0% | 25.0% (1 error) | 2.8 | 14,228 | 14.7 s |

**Question types:** fact 22, debugging 11, decision 10, temporal 4, abstention 4, multi-session 2. Every ablation gets all 4 abstention questions right on both models. Debugging and fact questions show the clearest gain from memory: on debugging, A0 scores 0% (4B) and 18% (8B) and the memory ablations 18–30%. Paired against A0, the best memory ablation wins 9 questions and loses 4 for 4B (A1, p = 0.27), and wins 8 and loses 1 for 8B (A3, p = 0.039).

## What we learned

1. **The first judge was too lenient, and that hid the effect of memory.**
   - Under judge prompt version 1, Qwen3-8B often answered "yes" to responses such as "the history does not mention this" or "I can't determine that", even when the question had an answer. It also passed generic advice on preference questions that used none of the user's details.
   - A0 sees little of each history (below) and refuses often, so it gained most: its LongMemEval score fell from 33% to 17% for both models when re-judged. Memory ablations lost 2–6 points.
   - Version 2 states both rules (SPEC §14, `eval/README.md`). Re-judging changed no "no" to "yes". We read every verdict that changed from yes to no, on both benchmarks: each was a refusal, a wrong or generic guess, or the model quoting the question back.
2. **Memory tools help, mostly the 8B model.**
   - 8B A1 beats A0 by 13 points (30% vs 17%): 11 questions gained, 3 lost, p = 0.057. 4B A1 is up 8 points (7 gained, 2 lost, p = 0.18).
   - The gains are on single-session-user, single-session-assistant, temporal and knowledge-update questions.
   - Median latency is 1.5–5× lower than A0, and dogfood prompts are up to half the size.
3. **A0 rarely sees the evidence.** It keeps a median of 4 of 48 sessions. The sessions holding the answer were fully inside that window for only 6 of the 60 questions, and partly inside for 4 more. A0's other correct answers come from general knowledge (for example, a common dilution ratio) or are abstention questions.
4. **The model finds its own question.** The proxy records the question being asked, dated with the wall clock (2026) while the history is dated 2023, and search returns it. With the projector, the question even becomes that session's title. 3–11 answers per ablation quote the question back, and almost none are right. This is a proxy bug, not only an eval artifact: the in-flight turn should not be a search result.
5. **Where memory does not help yet:**
   - **Preference questions:** no memory ablation calls a tool on any of the 10, on either model. The model gives generic advice instead.
   - **Multi-session questions:** one search finds one session, and the model answers from it. Summaries (M8) or a search plan that gathers across sessions are needed.
   - **SQL on 4B:** the 4B model writes `memory_query` SQL against views that do not exist and hits the 8-call budget 6–8 times per ablation; those answers are almost never right.
6. **A3 does not help on LongMemEval.**
   - That benchmark has no notes, so A3 adds only the two-line memory note. That note makes the 8B model use more tools: 2.5 calls instead of 1.8, and 14k tokens instead of 8k.
   - On dogfood, A3 is the best ablation for 8B and the worst for 4B. That is not a consistent effect; the wording of the note is worth testing.
7. **Errors (6 of 904 records).** They count as failures and are left out of the accuracy above.
   - **Context overflow (4).** Results within the 12,000-token budget, plus the prompt and tool definitions, exceeded the 16k context: 16.8k–23.9k actual tokens. The budget is counted with sijill's token estimate, which runs low against Qwen's tokenizer, and it does not depend on the upstream context size. A follow-up should make the result budget a fraction of the model's context, and leave headroom for estimation error.
   - **Malformed tool-call JSON (2).** Twice, a model wrote a `memory_query` argument with an unterminated SQL string. llama.cpp answered with HTTP 500 instead of returning the text, and the proxy passed the error through. No retry from sijill can fix this; it is a model and server limit.
8. **Retrieval quality is the next thing to measure.** In sampled misses, the model often searched once with the question's wording, got a similar but wrong session (or its own question), and stopped, or found the right session and answered from the snippet without reading it. The scent index (L1 titles, entities) did not improve accuracy (A2 against A1).

## Caveats

- 60 and 53 questions, one seed, temperature 0: treat differences under about 10 points as noise, and look at the paired counts rather than the totals.
- The judge is an 8B model, and the 8B runs judge themselves. Version 2 still passed one generic preference answer in a spot check, so preference scores remain noisy.
- The re-judge ran the same judge model and quantization on CPU rather than on the GPU.
- A0 sees only the newest history that fits 16k tokens. That is about an eighth of a LongMemEval-S history, so A0 is a weak baseline on purpose: it is what a small local model would get without memory.
