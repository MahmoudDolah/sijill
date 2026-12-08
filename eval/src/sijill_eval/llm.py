"""A minimal OpenAI-compatible chat client (stdlib only)."""

from __future__ import annotations

import json
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field


class ContextOverflow(Exception):
    """The upstream rejected the request as longer than its context."""


class UpstreamError(Exception):
    pass


@dataclass
class Reply:
    content: str
    usage: dict = field(default_factory=dict)
    headers: dict = field(default_factory=dict)
    latency_s: float = 0.0

    @property
    def memory_calls(self) -> int | None:
        v = self.headers.get("x-sijill-memory-calls")
        return int(v) if v is not None else None

    @property
    def memory_result_tokens(self) -> int | None:
        v = self.headers.get("x-sijill-memory-result-tokens")
        return int(v) if v is not None else None


_OVERFLOW_HINTS = ("context", "exceed", "too long", "n_ctx")


def chat(base_url: str, body: dict, timeout: float = 600.0, headers: dict | None = None) -> Reply:
    """POST /chat/completions under base_url (which ends in /v1)."""
    req = urllib.request.Request(
        base_url.rstrip("/") + "/chat/completions",
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json", **(headers or {})},
    )
    start = time.monotonic()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            data = json.load(resp)
            hdrs = {k.lower(): v for k, v in resp.headers.items()}
    except urllib.error.HTTPError as e:
        text = e.read().decode(errors="replace")
        if e.code == 400 and any(h in text.lower() for h in _OVERFLOW_HINTS):
            raise ContextOverflow(text[:300]) from e
        raise UpstreamError(f"HTTP {e.code}: {text[:300]}") from e
    except (urllib.error.URLError, TimeoutError) as e:
        raise UpstreamError(str(e)) from e
    latency = time.monotonic() - start
    try:
        content = data["choices"][0]["message"].get("content") or ""
    except (KeyError, IndexError, TypeError) as e:
        raise UpstreamError(f"malformed response: {str(data)[:300]}") from e
    return Reply(content=content, usage=data.get("usage") or {}, headers=hdrs, latency_s=latency)


def wait_ready(base_url: str, timeout: float = 300.0) -> None:
    """Wait until GET {base_url}/models answers (llama.cpp loads models slowly)."""
    deadline = time.monotonic() + timeout
    last = ""
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(base_url.rstrip("/") + "/models", timeout=5) as resp:
                if resp.status == 200:
                    return
        except Exception as e:  # noqa: BLE001 - any failure means "not yet"
            last = str(e)
        time.sleep(1)
    raise UpstreamError(f"upstream {base_url} not ready after {timeout:.0f}s: {last}")
