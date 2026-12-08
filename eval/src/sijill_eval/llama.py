"""Optionally run the model server: llama.cpp's server image in Docker.

The harness itself only needs an OpenAI-compatible URL; this module exists so
that one command can reproduce a table (PLAN M7). Thinking is turned off in
the chat template, so hybrid reasoning models (Qwen3) answer directly."""

from __future__ import annotations

import logging
import subprocess
from dataclasses import dataclass
from pathlib import Path

from . import llm

log = logging.getLogger("sijill_eval")

DEFAULT_IMAGE = "ghcr.io/ggml-org/llama.cpp:server-vulkan"


@dataclass
class LlamaServer:
    gguf: Path
    alias: str
    port: int = 8080
    context_tokens: int = 16384
    image: str = DEFAULT_IMAGE
    gpu: bool = True  # pass /dev/dri for Vulkan
    name: str = "sijill-eval-llm"

    @property
    def url(self) -> str:
        return f"http://127.0.0.1:{self.port}/v1"

    def command(self) -> list[str]:
        gguf = self.gguf.resolve()
        cmd = ["docker", "run", "-d", "--rm", "--name", self.name]
        if self.gpu:
            cmd += ["--device", "/dev/dri"]
        cmd += [
            "-v", f"{gguf.parent}:/models:ro",
            "-p", f"127.0.0.1:{self.port}:8080",
            self.image,
            "-m", f"/models/{gguf.name}",
            "--host", "0.0.0.0", "--port", "8080",
            "-c", str(self.context_tokens), "-np", "1",
            "-ngl", "99" if self.gpu else "0",
            "-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0",
            "--jinja", "--chat-template-kwargs", '{"enable_thinking":false}',
            "--alias", self.alias,
        ]  # fmt: skip
        return cmd

    def __enter__(self) -> LlamaServer:
        self.stop()
        log.info("starting %s on %s", self.gguf.name, self.url)
        subprocess.run(self.command(), check=True, capture_output=True)
        llm.wait_ready(self.url, timeout=600)
        return self

    def __exit__(self, *exc) -> None:
        self.stop()

    def stop(self) -> None:
        subprocess.run(["docker", "rm", "-f", self.name], capture_output=True, check=False)
