# Eval harness (SPEC §14). `make` runs the harness tests; `make ablate`
# reproduces the A0-A4 table for one model:
#
#   make ablate GGUF=/models/Qwen3-4B-Q4_K_M.gguf MODEL=qwen3-4b \
#       JUDGE_GGUF=/models/Qwen3-8B-Q4_K_M.gguf JUDGE=qwen3-8b \
#       DATA=/data/longmemeval_s_cleaned.json

DATASET   ?= longmemeval-s
PER_TYPE  ?= 10
SEED      ?= 0
ABLATIONS ?= A0,A1,A2,A3,A4
CONTEXT   ?= 16384
JUDGE     ?= $(MODEL)

.PHONY: all test ablate build

all: test

build:
	$(MAKE) -C .. build

test: build
	uv run pytest -q

ablate: build
	@test -n "$(MODEL)" -a -n "$(DATA)" -a -n "$(GGUF)" || { echo "need MODEL, GGUF and DATA"; exit 2; }
	uv run sijill-eval ablate --dataset $(DATASET) --data $(DATA) $(if $(QUESTIONS),--questions $(QUESTIONS)) \
		--per-type $(PER_TYPE) --seed $(SEED) --ablations $(ABLATIONS) --context-tokens $(CONTEXT) \
		--model $(MODEL) --gguf $(GGUF) --judge-model $(JUDGE) $(if $(JUDGE_GGUF),--judge-gguf $(JUDGE_GGUF))
