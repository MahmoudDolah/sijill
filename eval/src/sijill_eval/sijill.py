"""Run `sijill serve` against a fresh store and talk to it over HTTP (SPEC §7.1, §8.1.8)."""

from __future__ import annotations

import json
import os
import shutil
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path

# Projections a configuration needs caught up before questions are asked.
# l1_session_summaries is model-derived and only caught up when enabled.
DETERMINISTIC_PROJECTIONS = ("l0_facts", "l1_entities", "l1_session_titles")
SUMMARIES = "l1_session_summaries"

INGEST_BATCH = 200


class SijillError(Exception):
    pass


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


@dataclass
class ServeConfig:
    upstream: str
    inject_tools: bool = True
    inject_l0: bool = True
    projector: bool = True
    l0_max_tokens: int = 800
    max_calls: int = 8
    max_result_tokens: int = 12000
    max_seconds: float = 10.0
    summaries: bool = False
    summary_model: str = ""  # served by upstream

    def yaml(self, store: Path, proxy_port: int, admin_port: int) -> str:
        # JSON is valid YAML, so no YAML library is needed.
        return json.dumps(
            {
                "store": {"path": str(store)},
                "proxy": {
                    "listen": f"127.0.0.1:{proxy_port}",
                    "upstream": self.upstream,
                    "inject_tools": self.inject_tools,
                    "inject_l0": self.inject_l0,
                    "l0_max_tokens": self.l0_max_tokens,
                    "budget": {
                        "max_calls": self.max_calls,
                        "max_result_tokens": self.max_result_tokens,
                        "max_seconds": self.max_seconds,
                    },
                },
                "admin": {"listen": f"127.0.0.1:{admin_port}"},
                "projector": {
                    "enabled": self.projector,
                    "summaries": {
                        "enabled": self.summaries,
                        "endpoint": self.upstream,
                        "model": self.summary_model,
                    },
                },
            },
            indent=2,
        )


class Sijill:
    """One `sijill serve` process with its own fresh store, as a context manager."""

    def __init__(self, binary: str, cfg: ServeConfig, keep_dir: Path | None = None):
        self.binary = binary
        self.cfg = cfg
        self.keep_dir = keep_dir
        self.proc: subprocess.Popen | None = None
        self.dir: Path | None = None

    def __enter__(self) -> Sijill:
        self.dir = Path(tempfile.mkdtemp(prefix="sijill-eval-"))
        proxy_port, admin_port = free_port(), free_port()
        cfg_path = self.dir / "sijill.yaml"
        cfg_path.write_text(self.cfg.yaml(self.dir / "sijill.db", proxy_port, admin_port))
        self.proxy = f"http://127.0.0.1:{proxy_port}/v1"
        self.admin = f"http://127.0.0.1:{admin_port}/sijill/v1"
        self.log = open(self.dir / "serve.log", "wb")  # noqa: SIM115 - closed in __exit__
        self.proc = subprocess.Popen(
            [self.binary, "serve", "--config", str(cfg_path)],
            stdout=self.log,
            stderr=subprocess.STDOUT,
            env={**os.environ, "SIJILL_CONFIG": ""},
        )
        deadline = time.monotonic() + 15
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                raise SijillError(f"sijill serve exited: {self.tail_log()}")
            try:
                if self.health().get("store"):
                    return self
            except (urllib.error.URLError, ConnectionError, OSError):
                pass
            time.sleep(0.05)
        raise SijillError(f"sijill serve did not become healthy: {self.tail_log()}")

    def __exit__(self, *exc) -> None:
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=30)
            except subprocess.TimeoutExpired:
                self.proc.kill()
        self.log.close()
        if self.dir:
            if self.keep_dir:
                shutil.copytree(self.dir, self.keep_dir, dirs_exist_ok=True)
            shutil.rmtree(self.dir, ignore_errors=True)

    def tail_log(self, n: int = 2000) -> str:
        try:
            return (self.dir / "serve.log").read_text(errors="replace")[-n:]
        except OSError:
            return ""

    def _get(self, path: str) -> dict:
        with urllib.request.urlopen(self.admin + path, timeout=10) as resp:
            return json.load(resp)

    def health(self) -> dict:
        return self._get("/health")

    def ingest(self, events: list[dict]) -> int:
        """Append events through POST /sijill/v1/events; returns how many were new."""
        new = 0
        for i in range(0, len(events), INGEST_BATCH):
            body = json.dumps({"events": events[i : i + INGEST_BATCH]}).encode()
            req = urllib.request.Request(
                self.admin + "/events", data=body, headers={"Content-Type": "application/json"}
            )
            try:
                with urllib.request.urlopen(req, timeout=120) as resp:
                    res = json.load(resp)["results"]
            except urllib.error.HTTPError as e:
                raise SijillError(f"ingest failed: HTTP {e.code} {e.read()[:500]!r}") from e
            new += sum(1 for r in res if not r.get("duplicate"))
        return new

    def wait_projected(self, names=DETERMINISTIC_PROJECTIONS, timeout: float = 120.0) -> None:
        """Wait until the named projections have no lag (SPEC §8.1.8)."""
        deadline = time.monotonic() + timeout
        lags: dict = {}
        while time.monotonic() < deadline:
            lags = {p["name"]: p["lag"] for p in self.health().get("projections", [])}
            if all(lags.get(n) == 0 for n in names):
                return
            time.sleep(0.2)
        raise SijillError(f"projector did not catch up: {lags}")
