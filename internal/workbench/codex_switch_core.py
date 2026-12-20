#!/usr/bin/env python3
"""Isolated Codex profile switcher (V2) for Linux desktop and CLI environments.

Architecture: "In-place shared data + atomic private-slot swap" (zero symlinks).
  - Strictly isolated per profile (atomically moved on switch):
      * ~/.codex/{auth.json, installation_id, .codex-global-state.*, ...}
      * ~/.config/Codex/{Default, codex-browser-app, ...}
      * ~/.local/state/codex/*
      * ~/.local/share/desktop-apps/<id>/keyring/*
  - Shared in-place (never duplicated per account):
      * All modes (static runtime assets, ~560 MB saved per extra account):
        ~/.codex/{.tmp, plugins}
        ~/.config/Codex/{artifact-sessions, component_crx_cache, ...}
      * Light mode adds: AGENTS.md, skills, memories, memories_*.sqlite*
      * Shared mode (default) adds: sessions, session_index.jsonl*, state_5.sqlite*,
        thread_history_1.sqlite*, turn_metadata_1.sqlite*, sqlite/, attachments/,
        generated_images/, visualizations/ — with anti-risk sanitization of
        account ownership metadata and cross-account encrypted reasoning blocks.
  - Prunable transient caches/logs (logs_2.sqlite*, tmp/, Chromium caches, apt).

All state mutations hold an exclusive file lock. Credentials and tokens are
never emitted in logs, CLI output, or structured responses.
"""

from __future__ import annotations

import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
import copy
from dataclasses import dataclass, field
from datetime import datetime, timezone
import errno
import glob
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import tarfile
import tempfile
import time
from typing import Any, Callable
import urllib.error
import urllib.request
import uuid

try:
    import fcntl
except ImportError:  # pragma: no cover - Windows host test fallback
    fcntl = None  # type: ignore[assignment]


SCHEMA_VERSION = 2
DEFAULT_CODEX_APP_ID = "6f00924579d61bd1906bb521"
CODEX_CLI_BINARY = "/usr/lib/chatgpt/resources/codex"
WHAM_USAGE_URL = "https://chatgpt.com/backend-api/wham/usage"
SLOTS = ("codex_home", "config_codex", "state_codex", "keyring")
PROFILE_NAME_MAX = 48
PROFILE_NOTE_MAX = 160
VALID_DATA_MODES = ("shared", "light", "isolated")
VALID_POLICIES = ("most_headroom", "earliest_reset")

DEFAULT_SETTINGS: dict[str, Any] = {
    "data_mode": "shared",
    "auto_prune_on_switch": True,
    "auto_update_on_switch": False,
    "auto_switch": {
        "enabled": False,
        "threshold_5h": 95,
        "threshold_7d": 95,
        "interval_sec": 60,
        "policy": "most_headroom",
        "notify_only": False,
    },
}

# Static runtime/market assets kept in place in ALL modes (zero account data).
CODEX_STATIC_SHARED_ENTRIES: frozenset[str] = frozenset(
    {
        ".tmp",
        "plugins",
    }
)

# Shared in "light" and "shared" modes (skills, instructions, local memories).
CODEX_LIGHT_SHARED_ENTRIES: frozenset[str] = frozenset(
    {
        "AGENTS.md",
        "skills",
        "memories",
        "memories_1.sqlite",
        "memories_1.sqlite-wal",
        "memories_1.sqlite-shm",
        "memories_v2",
        "memories_v2_1.sqlite",
        "memories_v2_1.sqlite-wal",
        "memories_v2_1.sqlite-shm",
    }
)

# Shared only in "shared" mode (project threads, history, attachments).
CODEX_FULL_SHARED_ENTRIES: frozenset[str] = frozenset(
    {
        "sessions",
        "session_index.jsonl",
        "session_index.jsonl.lock",
        "state_5.sqlite",
        "state_5.sqlite-wal",
        "state_5.sqlite-shm",
        "thread_history_1.sqlite",
        "thread_history_1.sqlite-wal",
        "thread_history_1.sqlite-shm",
        "turn_metadata_1.sqlite",
        "turn_metadata_1.sqlite-wal",
        "turn_metadata_1.sqlite-shm",
        "sqlite",
        "attachments",
        "generated_images",
        "visualizations",
        ".sqlite-maintenance.lock",
    }
)

# Static Chromium / runtime components under ~/.config/Codex (zero credentials).
CONFIG_CODEX_STATIC_SHARED_ENTRIES: frozenset[str] = frozenset(
    {
        "artifact-sessions",
        "component_crx_cache",
        "WasmTtsEngine",
        "WidevineCdm",
        "CertificateRevocation",
        "OnDeviceHeadSuggestModel",
        "ActorSafetyLists",
        "hyphen-data",
        "ZxcvbnData",
        "executor-plugins",
        "OptimizationHints",
        "Subresource Filter",
        "PKIMetadata",
        "Dictionaries",
        "Crowd Deny",
        "SafetyTips",
        "OptimizationGuideModelsManifest",
        "OptGuidePredictionModels",
        "MEIPreload",
        "FileTypePolicies",
        "CaptchaProviders",
        "AmountExtractionHeuristicRegexes",
        "extensions_crx_cache",
    }
)

# Pure transient logs and caches safe to prune.
CODEX_PRUNABLE_ENTRIES: frozenset[str] = frozenset(
    {
        "logs_2.sqlite",
        "logs_2.sqlite-wal",
        "logs_2.sqlite-shm",
        "tmp",
    }
)

CODEX_LIGHT_SHARED_RE = re.compile(r"^memories(?:_v\d+)?_\d+\.sqlite(?:-(?:wal|shm))?$")
CODEX_FULL_SHARED_RE = re.compile(r"^(?:state|thread_history|turn_metadata)_\d+\.sqlite(?:-(?:wal|shm))?$")
CODEX_PRUNABLE_RE = re.compile(r"^logs_\d+\.sqlite(?:-(?:wal|shm))?$")
CODEX_STATE_DB_RE = re.compile(r"^state_\d+\.sqlite$")
CODEX_THREAD_HISTORY_DB_RE = re.compile(r"^thread_history_\d+\.sqlite$")
CODEX_TURN_METADATA_DB_RE = re.compile(r"^turn_metadata_\d+\.sqlite$")
CODEX_MEMORIES_DB_RE = re.compile(r"^memories(?:_v\d+)?_\d+\.sqlite$")

CONFIG_CODEX_PRUNABLE_TOP: frozenset[str] = frozenset(
    {
        "BrowserMetrics-spare.pma",
        "BrowserMetrics",
        "Crash Reports",
        "GPUPersistentCache",
        "GrShaderCache",
        "GraphiteDawnCache",
        "ShaderCache",
        "sentry",
    }
)

CONFIG_CODEX_PRUNABLE_DEFAULT_SUBS: tuple[str, ...] = (
    "Cache",
    "Code Cache",
    "GPUCache",
    "DawnGraphiteCache",
    "DawnWebGPUCache",
    "Service Worker/CacheStorage",
    "Service Worker/ScriptCache",
)

SHARED_SQLITE_FILES: tuple[str, ...] = (
    "state_5.sqlite",
    "thread_history_1.sqlite",
    "turn_metadata_1.sqlite",
    "memories_1.sqlite",
    "memories_v2_1.sqlite",
    "sqlite/codex.db",
)

BACKUP_META_FILES: tuple[str, ...] = (
    "state_5.sqlite",
    "session_index.jsonl",
    "sqlite/codex.db",
    "memories_1.sqlite",
    "turn_metadata_1.sqlite",
    "config.toml",
)

USER_CACHE_PRUNABLE_DIRS: tuple[str, ...] = (
    "tool-downloads",
    "pip",
)


class SwitchError(RuntimeError):
    """Domain error raised on invalid inputs, busy processes, or I/O failures."""


@dataclass
class SwitchConfig:
    """Paths and runtime hooks for profile operations (injectable for tests)."""

    home: Path = field(default_factory=Path.home)
    switcher_dir: Path | None = None
    desktop_apps_lib: Path = Path("/usr/local/lib/desktop-apps")
    codex_app_id: str | None = None
    codex_cli_path: str = CODEX_CLI_BINARY
    stop_timeout_sec: float = 15.0
    quota_timeout_sec: float = 10.0
    active_gen_window_sec: float = 15.0
    is_service_active_fn: Callable[[str], bool] | None = None
    stop_service_fn: Callable[[str], None] | None = None
    find_codex_pids_fn: Callable[[], list[int]] | None = None
    terminate_pids_fn: Callable[[list[int]], None] | None = None
    fetch_usage_fn: Callable[[str, str, float], dict[str, Any]] | None = None
    app_version_fn: Callable[[bool], dict[str, Any]] | None = None
    apt_clean_fn: Callable[[], int] | None = None

    def __post_init__(self) -> None:
        self.home = Path(self.home)
        if self.switcher_dir is None:
            self.switcher_dir = self.home / ".codex-switcher"
        else:
            self.switcher_dir = Path(self.switcher_dir)
        self.desktop_apps_lib = Path(self.desktop_apps_lib)

    @property
    def resolved_app_id(self) -> str:
        if self.codex_app_id:
            return self.codex_app_id
        detected = detect_codex_app_id(self.desktop_apps_lib)
        self.codex_app_id = detected or DEFAULT_CODEX_APP_ID
        return self.codex_app_id

    @property
    def service_unit(self) -> str:
        return f"desktop-{self.resolved_app_id}.service"

    @property
    def state_path(self) -> Path:
        assert self.switcher_dir is not None
        return self.switcher_dir / "state.json"

    @property
    def lock_path(self) -> Path:
        assert self.switcher_dir is not None
        return self.switcher_dir / "lock"

    @property
    def profiles_dir(self) -> Path:
        assert self.switcher_dir is not None
        return self.switcher_dir / "profiles"

    @property
    def backups_dir(self) -> Path:
        assert self.switcher_dir is not None
        return self.switcher_dir / "backups"

    def live_slot_paths(self) -> dict[str, Path]:
        return {
            "codex_home": self.home / ".codex",
            "config_codex": self.home / ".config" / "Codex",
            "state_codex": self.home / ".local" / "state" / "codex",
            "keyring": self.home / ".local" / "share" / "desktop-apps" / self.resolved_app_id / "keyring",
        }

    def profile_dir(self, profile_id: str) -> Path:
        return self.profiles_dir / profile_id

    def profile_slot_paths(self, profile_id: str) -> dict[str, Path]:
        base = self.profile_dir(profile_id)
        return {slot: base / slot for slot in SLOTS}


def utc_now_iso() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def _default_settings() -> dict[str, Any]:
    return copy.deepcopy(DEFAULT_SETTINGS)


def _normalize_settings(raw: Any) -> dict[str, Any]:
    out = _default_settings()
    if not isinstance(raw, dict):
        return out
    mode = str(raw.get("data_mode") or "").strip().lower()
    if mode in VALID_DATA_MODES:
        out["data_mode"] = mode
    if "auto_prune_on_switch" in raw:
        out["auto_prune_on_switch"] = bool(raw.get("auto_prune_on_switch"))
    if "auto_update_on_switch" in raw:
        out["auto_update_on_switch"] = bool(raw.get("auto_update_on_switch"))
    auto_raw = raw.get("auto_switch")
    if isinstance(auto_raw, dict):
        auto = out["auto_switch"]
        if "enabled" in auto_raw:
            auto["enabled"] = bool(auto_raw.get("enabled"))
        if "notify_only" in auto_raw:
            auto["notify_only"] = bool(auto_raw.get("notify_only"))
        for key, lo, hi in (("threshold_5h", 1, 100), ("threshold_7d", 1, 100), ("interval_sec", 15, 3600)):
            if key in auto_raw:
                try:
                    auto[key] = max(lo, min(hi, int(auto_raw[key])))
                except (TypeError, ValueError):
                    pass
        policy = str(auto_raw.get("policy") or "").strip().lower()
        if policy in VALID_POLICIES:
            auto["policy"] = policy
    return out


def _shared_entry_set(slot: str, data_mode: str) -> frozenset[str]:
    """Return top-level entry names that remain in place in the live directory."""
    if slot == "codex_home":
        if data_mode == "shared":
            return CODEX_STATIC_SHARED_ENTRIES | CODEX_LIGHT_SHARED_ENTRIES | CODEX_FULL_SHARED_ENTRIES
        if data_mode == "light":
            return CODEX_STATIC_SHARED_ENTRIES | CODEX_LIGHT_SHARED_ENTRIES
        return CODEX_STATIC_SHARED_ENTRIES
    if slot == "config_codex":
        return CONFIG_CODEX_STATIC_SHARED_ENTRIES
    return frozenset()


def _static_shared_entry_set(slot: str) -> frozenset[str]:
    """Return strictly static (non-user-data) shared entries safe to deduplicate."""
    if slot == "codex_home":
        return CODEX_STATIC_SHARED_ENTRIES
    if slot == "config_codex":
        return CONFIG_CODEX_STATIC_SHARED_ENTRIES
    return frozenset()


def _is_shared_entry(name: str, slot: str, data_mode: str) -> bool:
    """Return whether a top-level entry remains in place (fixed sets + versioned SQLite regex)."""
    if name in _shared_entry_set(slot, data_mode):
        return True
    if slot == "codex_home":
        if data_mode in ("shared", "light") and CODEX_LIGHT_SHARED_RE.match(name):
            return True
        if data_mode == "shared" and CODEX_FULL_SHARED_RE.match(name):
            return True
    return False


def _is_prunable_codex_entry(name: str) -> bool:
    return name in CODEX_PRUNABLE_ENTRIES or bool(CODEX_PRUNABLE_RE.match(name))


def _is_migratable_shared_entry(name: str) -> bool:
    return (
        name in CODEX_LIGHT_SHARED_ENTRIES
        or name in CODEX_FULL_SHARED_ENTRIES
        or bool(CODEX_LIGHT_SHARED_RE.match(name))
        or bool(CODEX_FULL_SHARED_RE.match(name))
    )


def _find_matching_files(directory: Path, pattern: re.Pattern[str]) -> list[Path]:
    if not directory.is_dir():
        return []
    matches: list[Path] = []
    try:
        for entry in sorted(directory.iterdir(), key=lambda p: p.name):
            if entry.is_file() and not entry.is_symlink() and pattern.match(entry.name):
                matches.append(entry)
    except OSError:
        return []
    return matches


def detect_codex_app_id(desktop_apps_lib: Path) -> str | None:
    """Locate the installed Codex desktop app ID from root app records."""
    if not desktop_apps_lib.is_dir():
        return None
    try:
        entries = sorted(desktop_apps_lib.iterdir())
    except OSError:
        return None
    for entry in entries:
        if not entry.is_dir() or not re.fullmatch(r"[0-9a-f]{24}", entry.name):
            continue
        record_path = entry / "app.json"
        try:
            data = json.loads(record_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            continue
        package = str(data.get("package", "")).strip().lower()
        command = data.get("command") or []
        cmd0 = str(command[0]) if isinstance(command, list) and command else ""
        schemes = data.get("schemes") or []
        if (
            package == "chatgpt"
            or cmd0.endswith("/chatgpt")
            or cmd0.endswith("/codex-launcher")
            or ("codex" in schemes if isinstance(schemes, list) else False)
        ):
            return entry.name
    return None


def _ensure_private_dir(path: Path) -> None:
    path.mkdir(parents=True, exist_ok=True)
    if os.name == "posix":
        try:
            os.chmod(path, 0o700)
        except OSError:
            pass


def _atomic_write_json(path: Path, data: dict[str, Any]) -> None:
    _ensure_private_dir(path.parent)
    encoded = (json.dumps(data, indent=2, ensure_ascii=False, sort_keys=False) + "\n").encode("utf-8")
    fd, tmp_name = tempfile.mkstemp(prefix=".state.", suffix=".tmp", dir=str(path.parent))
    try:
        if os.name == "posix":
            try:
                os.fchmod(fd, 0o600)
            except OSError:
                pass
        with os.fdopen(fd, "wb") as handle:
            handle.write(encoded)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_name, path)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise


def _force_writable_and_retry(func: Any, target: str, _exc: Any = None) -> None:
    """Handle read-only directories/files (e.g. artifact-sessions runtime-generations 0500)."""
    try:
        parent = os.path.dirname(target)
        if parent:
            os.chmod(parent, os.stat(parent).st_mode | 0o700)
    except OSError:
        pass
    try:
        st = os.lstat(target)
        if not os.path.islink(target):
            os.chmod(target, st.st_mode | 0o700)
    except OSError:
        pass
    func(target)


def _remove_path(path: Path) -> int:
    """Delete a file, symlink, or directory tree (including 0500 trees) and return reclaimed bytes."""
    if not path.exists() and not path.is_symlink():
        return 0
    if path.is_symlink() or path.is_file():
        try:
            sz = path.lstat().st_size if not path.is_symlink() else 0
            try:
                path.unlink()
            except PermissionError:
                _force_writable_and_retry(os.unlink, str(path))
            return sz
        except OSError:
            return 0
    sz = dir_size_bytes(path)
    try:
        if sys.version_info >= (3, 12):
            shutil.rmtree(path, onexc=_force_writable_and_retry)
        else:
            shutil.rmtree(path, onerror=_force_writable_and_retry)
        return sz
    except OSError:
        return 0


def _decode_jwt_payload(token: str) -> dict[str, Any]:
    """Decode JWT payload locally for display metadata without emitting secrets."""
    if not isinstance(token, str) or token.count(".") < 2:
        return {}
    part = token.split(".")[1]
    padded = part + "=" * (-len(part) % 4)
    try:
        raw = base64.urlsafe_b64decode(padded.encode("ascii"))
        parsed = json.loads(raw.decode("utf-8"))
        return parsed if isinstance(parsed, dict) else {}
    except Exception:
        return {}


def _mask_identifier(value: str) -> str:
    value = value.strip()
    if not value:
        return ""
    if len(value) <= 10:
        return value[:2] + "..." + value[-2:] if len(value) > 4 else value
    return value[:6] + "..." + value[-4:]


def _read_auth_dict(codex_home: Path) -> dict[str, Any] | None:
    auth_file = codex_home / "auth.json"
    if not auth_file.is_file():
        return None
    try:
        data = json.loads(auth_file.read_text(encoding="utf-8"))
        return data if isinstance(data, dict) else None
    except (OSError, ValueError):
        return None


def _count_session_index(codex_home: Path) -> int:
    session_index = codex_home / "session_index.jsonl"
    if not session_index.is_file():
        return 0
    try:
        with session_index.open("r", encoding="utf-8", errors="ignore") as handle:
            return sum(1 for line in handle if line.strip())
    except OSError:
        return 0


def inspect_codex_home(codex_home: Path) -> dict[str, Any]:
    """Read non-sensitive account metadata from a CODEX_HOME directory."""
    meta: dict[str, Any] = {
        "logged_in": False,
        "auth_mode": "",
        "email": "",
        "display_name": "",
        "plan": "",
        "account_id": "",
        "account_id_masked": "",
        "subscription_until": "",
        "last_refresh": "",
        "session_count": 0,
    }
    if not codex_home.is_dir():
        return meta

    meta["session_count"] = _count_session_index(codex_home)

    auth = _read_auth_dict(codex_home)
    if not auth:
        return meta

    auth_mode = str(auth.get("auth_mode") or "").strip()
    last_refresh = str(auth.get("last_refresh") or "").strip()
    tokens = auth.get("tokens")
    api_key = auth.get("OPENAI_API_KEY")

    meta["auth_mode"] = auth_mode
    meta["last_refresh"] = last_refresh

    if isinstance(tokens, dict) and (
        tokens.get("access_token") or tokens.get("id_token") or tokens.get("refresh_token")
    ):
        meta["logged_in"] = True
        claims = _decode_jwt_payload(str(tokens.get("id_token") or ""))
        auth_claims = claims.get("https://api.openai.com/auth")
        if not isinstance(auth_claims, dict):
            auth_claims = {}

        email = str(claims.get("email") or "").strip()
        name = str(claims.get("name") or "").strip()
        plan = str(auth_claims.get("chatgpt_plan_type") or "").strip()
        account_id = str(tokens.get("account_id") or auth_claims.get("chatgpt_account_id") or "").strip()
        sub_until = str(auth_claims.get("chatgpt_subscription_active_until") or "").strip()

        meta["email"] = email
        meta["display_name"] = name
        meta["plan"] = plan
        meta["account_id"] = account_id
        meta["account_id_masked"] = _mask_identifier(account_id)
        meta["subscription_until"] = sub_until
        if not meta["auth_mode"]:
            meta["auth_mode"] = "chatgpt"
    elif isinstance(api_key, str) and api_key.strip():
        meta["logged_in"] = True
        if not meta["auth_mode"]:
            meta["auth_mode"] = "api_key"

    return meta


def _normalize_window(raw: dict[str, Any] | None, *, default_minutes: int) -> dict[str, Any] | None:
    if not isinstance(raw, dict):
        return None
    used = raw.get("used_percent")
    if used is None:
        return None
    try:
        used_pct = round(max(0.0, min(100.0, float(used))), 1)
    except (TypeError, ValueError):
        return None

    window_minutes = raw.get("window_minutes")
    if window_minutes is None and raw.get("limit_window_seconds") is not None:
        try:
            window_minutes = int(round(float(raw["limit_window_seconds"]) / 60.0))
        except (TypeError, ValueError):
            window_minutes = default_minutes
    elif window_minutes is not None:
        try:
            window_minutes = int(window_minutes)
        except (TypeError, ValueError):
            window_minutes = default_minutes
    else:
        window_minutes = default_minutes

    reset_at = raw.get("reset_at")
    if reset_at is None:
        reset_at = raw.get("resets_at")
    reset_ts = 0
    if reset_at is not None:
        try:
            reset_ts = int(reset_at)
        except (TypeError, ValueError):
            reset_ts = 0

    return {
        "used_percent": used_pct,
        "window_minutes": window_minutes,
        "reset_at": reset_ts,
    }


def _read_latest_rate_limits_from_tail(fp: str, chunk_size: int = 65536) -> dict[str, Any] | None:
    """Scan a session JSONL backwards in 64 KiB blocks and return the latest rate_limits."""
    try:
        with open(fp, "rb") as handle:
            handle.seek(0, os.SEEK_END)
            pos = handle.tell()
            carry = b""
            while pos > 0:
                read_size = min(chunk_size, pos)
                pos -= read_size
                handle.seek(pos)
                buf = handle.read(read_size) + carry
                lines = buf.split(b"\n")
                if pos > 0:
                    carry = lines[0]
                    lines = lines[1:]
                else:
                    carry = b""
                for raw_line in reversed(lines):
                    if b"rate_limits" not in raw_line:
                        continue
                    try:
                        obj = json.loads(raw_line.decode("utf-8", errors="ignore"))
                    except ValueError:
                        continue
                    payload = obj.get("payload") if isinstance(obj, dict) else None
                    if isinstance(payload, dict) and isinstance(payload.get("rate_limits"), dict):
                        return payload["rate_limits"]
    except OSError:
        return None
    return None


def inspect_local_quota(codex_home: Path, min_mtime: int = 0) -> dict[str, Any] | None:
    """Read the latest local rate_limits snapshot recorded in session logs (no network)."""
    sessions_dir = codex_home / "sessions"
    if not sessions_dir.is_dir():
        return None
    pattern = str(sessions_dir / "**" / "*.jsonl")
    files = glob.glob(pattern, recursive=True)
    if not files:
        return None
    files.sort(key=lambda p: os.path.getmtime(p) if os.path.exists(p) else 0, reverse=True)

    for fp in files[:5]:
        try:
            mtime = int(os.path.getmtime(fp))
        except OSError:
            continue
        if min_mtime > 0 and mtime <= min_mtime:
            continue
        latest_rl = _read_latest_rate_limits_from_tail(fp)
        if latest_rl:
            primary = _normalize_window(latest_rl.get("primary"), default_minutes=300)
            secondary = _normalize_window(latest_rl.get("secondary"), default_minutes=10080)
            if primary or secondary:
                credits = latest_rl.get("credits") if isinstance(latest_rl.get("credits"), dict) else {}
                limit_reached = bool(latest_rl.get("rate_limit_reached_type")) or (
                    (primary is not None and primary["used_percent"] >= 100)
                    or (secondary is not None and secondary["used_percent"] >= 100)
                )
                return {
                    "source": "local_session",
                    "fetched_at": datetime.fromtimestamp(mtime, tz=timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                    "fetched_ts": mtime,
                    "plan_type": str(latest_rl.get("plan_type") or ""),
                    "allowed": not limit_reached,
                    "limit_reached": limit_reached,
                    "primary": primary,
                    "secondary": secondary,
                    "credits": {
                        "has_credits": bool(credits.get("has_credits")),
                        "unlimited": bool(credits.get("unlimited")),
                        "balance": str(credits.get("balance") or "0"),
                    },
                    "error": "",
                }
    return None


def _default_fetch_usage(access_token: str, account_id: str, timeout: float) -> dict[str, Any]:
    headers = {
        "Authorization": f"Bearer {access_token}",
        "User-Agent": "codex-cli",
        "Accept": "application/json",
    }
    if account_id:
        headers["ChatGPT-Account-Id"] = account_id
    req = urllib.request.Request(WHAM_USAGE_URL, headers=headers, method="GET")
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read(1 << 20).decode("utf-8"))


def normalize_wham_usage(raw: dict[str, Any]) -> dict[str, Any]:
    """Normalize wham/usage payload into a clean, secret-free quota object."""
    rl = raw.get("rate_limit") if isinstance(raw.get("rate_limit"), dict) else {}
    primary = _normalize_window(rl.get("primary_window"), default_minutes=300)
    secondary = _normalize_window(rl.get("secondary_window"), default_minutes=10080)
    credits = raw.get("credits") if isinstance(raw.get("credits"), dict) else {}
    now_ts = int(time.time())
    return {
        "source": "live",
        "fetched_at": utc_now_iso(),
        "fetched_ts": now_ts,
        "plan_type": str(raw.get("plan_type") or ""),
        "allowed": bool(rl.get("allowed", True)),
        "limit_reached": bool(rl.get("limit_reached", False)),
        "primary": primary,
        "secondary": secondary,
        "credits": {
            "has_credits": bool(credits.get("has_credits")),
            "unlimited": bool(credits.get("unlimited")),
            "balance": str(credits.get("balance") or "0"),
        },
        "error": "",
    }


def effective_window_usage(window: dict[str, Any] | None, now_ts: int | None = None) -> float:
    """Return effective used percentage, treating already-reset windows as 0%."""
    if not isinstance(window, dict):
        return 0.0
    now = int(time.time()) if now_ts is None else now_ts
    reset_at = int(window.get("reset_at") or 0)
    if reset_at > 0 and now >= reset_at:
        return 0.0
    try:
        return float(window.get("used_percent") or 0.0)
    except (TypeError, ValueError):
        return 0.0


def _soonest_reset_ts(quota: dict[str, Any] | None, now_ts: int) -> int:
    if not isinstance(quota, dict):
        return 10**12
    vals: list[int] = []
    for key in ("primary", "secondary"):
        win = quota.get(key)
        if isinstance(win, dict):
            rt = int(win.get("reset_at") or 0)
            if rt > now_ts:
                vals.append(rt)
    return min(vals) if vals else 10**12


def _is_quota_limit_hit(quota: dict[str, Any] | None, now_ts: int) -> bool:
    """Treat limit_reached as cleared if the triggering window has already reset."""
    if not isinstance(quota, dict) or not quota.get("limit_reached"):
        return False
    primary = quota.get("primary")
    secondary = quota.get("secondary")
    p5 = effective_window_usage(primary, now_ts)
    p7 = effective_window_usage(secondary, now_ts)
    if isinstance(primary, dict):
        r5 = int(primary.get("reset_at") or 0)
        if r5 > 0 and now_ts >= r5:
            return p7 >= 100.0
    if isinstance(secondary, dict):
        r7 = int(secondary.get("reset_at") or 0)
        if r7 > 0 and now_ts >= r7:
            return p5 >= 100.0
    return p5 > 0.0 or p7 > 0.0


def _quota_has_auth_error(quota: dict[str, Any] | None) -> bool:
    if not isinstance(quota, dict):
        return False
    try:
        code = int(quota.get("http_status") or 0)
    except (TypeError, ValueError):
        code = 0
    if code in (401, 403):
        return True
    err_text = str(quota.get("error") or "")
    return "令牌已失效" in err_text or "401" in err_text or "403" in err_text


def pick_recommended_profile_id(
    views: list[dict[str, Any]],
    now_ts: int | None = None,
    policy: str = "most_headroom",
    require_auto_pool: bool = False,
    threshold_5h: float = 100.0,
    threshold_7d: float = 100.0,
    exclude_ids: set[str] | None = None,
) -> str | None:
    """Suggest the healthiest inactive logged-in account based on policy & pool."""
    now = int(time.time()) if now_ts is None else now_ts
    eff_policy = policy if policy in VALID_POLICIES else "most_headroom"
    candidates: list[tuple[Any, ...]] = []
    active_account_id = ""
    for item in views:
        if item.get("active"):
            active_account_id = str(item.get("account_id") or "").strip().lower()
            break

    for item in views:
        if item.get("active") or not item.get("logged_in"):
            continue
        if exclude_ids and item.get("id") in exclude_ids:
            continue
        if active_account_id:
            item_acct = str(item.get("account_id") or "").strip().lower()
            if item_acct and item_acct == active_account_id:
                continue
        if require_auto_pool and not item.get("auto_pool", True):
            continue
        quota = item.get("quota")
        if _quota_has_auth_error(quota):
            continue
        if isinstance(quota, dict) and (quota.get("primary") or quota.get("secondary")):
            p5 = effective_window_usage(quota.get("primary"), now)
            p7 = effective_window_usage(quota.get("secondary"), now)
            hit_limit = _is_quota_limit_hit(quota, now)
            blocked = 1 if (hit_limit or p5 >= threshold_5h or p7 >= threshold_7d) else 0
            soonest = _soonest_reset_ts(quota, now)
            no_snapshot = 0
        else:
            p5, p7 = 50.0, 50.0
            blocked = 0
            soonest = 10**12
            no_snapshot = 1

        if eff_policy == "earliest_reset":
            candidates.append((blocked, no_snapshot, soonest, p5, p7, item["id"]))
        else:
            candidates.append((blocked, no_snapshot, p5, p7, item["id"]))

    if not candidates:
        return None
    candidates.sort()
    if candidates[0][0] == 1:
        return None
    return str(candidates[0][-1])


def dir_size_bytes(path: Path) -> int:
    """Compute directory or file size in bytes without following symlinks."""
    if not path.exists() or path.is_symlink():
        return 0
    if path.is_file():
        try:
            return path.lstat().st_size
        except OSError:
            return 0
    total = 0
    stack = [path]
    while stack:
        current = stack.pop()
        try:
            with os.scandir(current) as it:
                for entry in it:
                    try:
                        if entry.is_symlink():
                            continue
                        if entry.is_dir(follow_symlinks=False):
                            stack.append(Path(entry.path))
                        elif entry.is_file(follow_symlinks=False):
                            total += entry.stat(follow_symlinks=False).st_size
                    except OSError:
                        continue
        except OSError:
            continue
    return total


def extract_safe_config_toml(source_config: Path) -> str:
    """Extract only non-identity UI/model/project-trust preferences from config.toml."""
    if not source_config.is_file():
        return ""
    try:
        lines = source_config.read_text(encoding="utf-8", errors="ignore").splitlines()
    except OSError:
        return ""

    allowed_top_keys = ("model", "model_reasoning_effort", "service_tier")
    kept_top: list[str] = []
    kept_sections: list[str] = []

    current_section: str | None = None
    keep_current = False

    for raw_line in lines:
        stripped = raw_line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if stripped.startswith("[") and stripped.endswith("]"):
            current_section = stripped
            keep_current = (
                stripped == "[desktop]"
                or stripped.startswith("[projects.")
                or stripped == "[tui]"
            )
            if keep_current:
                if kept_sections:
                    kept_sections.append("")
                kept_sections.append(raw_line)
            continue

        if current_section is None:
            key = stripped.split("=", 1)[0].strip()
            if key in allowed_top_keys:
                kept_top.append(raw_line)
        elif keep_current:
            kept_sections.append(raw_line)

    output: list[str] = []
    if kept_top:
        output.extend(kept_top)
    if kept_sections:
        if output:
            output.append("")
        output.extend(kept_sections)
    if not output:
        return ""
    return "\n".join(output).rstrip() + "\n"


def _parse_toml_sections(path: Path) -> tuple[list[str], list[tuple[str, list[str]]]]:
    """Minimal section parser for config.toml safe project-block merging."""
    if not path.is_file():
        return [], []
    try:
        lines = path.read_text(encoding="utf-8", errors="ignore").splitlines()
    except OSError:
        return [], []
    top: list[str] = []
    sections: list[tuple[str, list[str]]] = []
    cur_header: str | None = None
    cur_body: list[str] = []
    for line in lines:
        stripped = line.strip()
        if stripped.startswith("[") and stripped.endswith("]"):
            if cur_header is not None:
                sections.append((cur_header, cur_body))
            cur_header = stripped
            cur_body = [line]
        elif cur_header is None:
            top.append(line)
        else:
            cur_body.append(line)
    if cur_header is not None:
        sections.append((cur_header, cur_body))
    return top, sections


def merge_trusted_projects_toml(source_configs: list[Path], target_config: Path) -> int:
    """Append missing [projects.*] sections from source_configs into target_config."""
    existing_top, existing_sections = _parse_toml_sections(target_config)
    seen_headers = {hdr for hdr, _ in existing_sections}
    added_blocks: list[list[str]] = []
    for src in source_configs:
        if not src.is_file() or src == target_config:
            continue
        _, src_sections = _parse_toml_sections(src)
        for hdr, body in src_sections:
            if hdr.startswith("[projects.") and hdr not in seen_headers:
                seen_headers.add(hdr)
                added_blocks.append(body)
    if not added_blocks:
        return 0
    lines: list[str] = list(existing_top)
    for _, body in existing_sections:
        if lines and lines[-1].strip():
            lines.append("")
        lines.extend(body)
    for block in added_blocks:
        if lines and lines[-1].strip():
            lines.append("")
        lines.extend(block)
    _ensure_private_dir(target_config.parent)
    text = "\n".join(lines).rstrip() + "\n"
    fd, tmp_name = tempfile.mkstemp(prefix=".cfg.", suffix=".tmp", dir=str(target_config.parent))
    try:
        if os.name == "posix":
            try:
                os.fchmod(fd, 0o600)
            except OSError:
                pass
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)
        os.replace(tmp_name, target_config)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise
    return len(added_blocks)


def copy_personal_instructions(source_codex_home: Path, target_codex_home: Path) -> list[str]:
    """Copy user-authored AGENTS.md and skills/ into a new profile (no auth/history)."""
    copied: list[str] = []
    agents_md = source_codex_home / "AGENTS.md"
    if agents_md.is_file() and not agents_md.is_symlink():
        try:
            shutil.copy2(agents_md, target_codex_home / "AGENTS.md")
            copied.append("AGENTS.md")
        except OSError:
            pass
    skills_dir = source_codex_home / "skills"
    if skills_dir.is_dir() and not skills_dir.is_symlink():
        dst_skills = target_codex_home / "skills"
        try:
            shutil.copytree(skills_dir, dst_skills, symlinks=False, dirs_exist_ok=True)
            copied.append("skills")
        except OSError:
            pass
    return copied


def _sanitize_name(name: str) -> str:
    cleaned = re.sub(r"\s+", " ", str(name or "").strip())
    if not cleaned:
        raise SwitchError("账号名称不能为空。")
    if len(cleaned) > PROFILE_NAME_MAX:
        raise SwitchError(f"账号名称不能超过 {PROFILE_NAME_MAX} 个字符。")
    if any(ord(ch) < 32 for ch in cleaned):
        raise SwitchError("账号名称不能包含控制字符。")
    return cleaned


def _sanitize_note(note: str | None) -> str:
    cleaned = re.sub(r"\s+", " ", str(note or "").strip())
    if len(cleaned) > PROFILE_NOTE_MAX:
        raise SwitchError(f"备注不能超过 {PROFILE_NOTE_MAX} 个字符。")
    if any(ord(ch) < 32 for ch in cleaned):
        raise SwitchError("备注不能包含控制字符。")
    return cleaned


# ---------------------------------------------------------------------------
# SQLite helpers, anti-risk sanitization, and cross-account history merging
# ---------------------------------------------------------------------------

def _table_exists(conn: sqlite3.Connection, table: str) -> bool:
    row = conn.execute(
        "SELECT 1 FROM sqlite_master WHERE type='table' AND name=?",
        (table,),
    ).fetchone()
    return row is not None


def _table_columns(conn: sqlite3.Connection, table: str) -> list[str]:
    if not _table_exists(conn, table):
        return []
    return [str(row[1]) for row in conn.execute(f'PRAGMA table_info("{table}")')]


def _wal_checkpoint(db_path: Path, vacuum: bool = False) -> None:
    if not db_path.is_file():
        return
    try:
        conn = sqlite3.connect(str(db_path), timeout=5.0)
        try:
            conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            conn.commit()
            if vacuum:
                conn.execute("VACUUM")
        finally:
            conn.close()
    except sqlite3.Error:
        pass


def _sqlite_ro_uri(db_path: Path) -> str:
    return db_path.resolve().as_uri() + "?mode=ro"


def _copy_validated_sqlite(src_db: Path, dst_db: Path) -> None:
    """Validate src_db can be opened as SQLite before copying it into live shared store."""
    chk = sqlite3.connect(_sqlite_ro_uri(src_db), uri=True)
    try:
        chk.execute("SELECT name FROM sqlite_master LIMIT 1").fetchall()
    finally:
        chk.close()
    _ensure_private_dir(dst_db.parent)
    shutil.copy2(src_db, dst_db)
    for ext in ("-wal", "-shm"):
        side = Path(str(src_db) + ext)
        if side.is_file():
            shutil.copy2(side, Path(str(dst_db) + ext))
    _wal_checkpoint(dst_db, vacuum=False)


ROLLOUT_SANITIZER_VERSION = 3
_UNREPLAYABLE_RESPONSE_ITEM_TYPES = frozenset({"reasoning", "compaction", "compaction_summary"})
_UNREPLAYABLE_NESTED_ITEM_TYPES = frozenset({"reasoning", "compaction", "compaction_summary", "encrypted_content"})
_ENCRYPTED_SECRET_KEYS = frozenset({"encrypted_content", "internal_chat_message_metadata_passthrough"})


def _strip_reasoning_secrets_from_dict(obj: dict[str, Any]) -> bool:
    changed = False
    for key in _ENCRYPTED_SECRET_KEYS:
        if key in obj:
            del obj[key]
            changed = True
    return changed


def _strip_encrypted_recursive(value: Any) -> bool:
    """Recursively remove unverifiable account-bound encrypted fields."""
    changed = False
    if isinstance(value, dict):
        for key in list(value.keys()):
            if key in _ENCRYPTED_SECRET_KEYS:
                del value[key]
                changed = True
            else:
                if _strip_encrypted_recursive(value[key]):
                    changed = True
    elif isinstance(value, list):
        kept: list[Any] = []
        list_changed = False
        for item in value:
            if isinstance(item, dict) and str(item.get("type") or "") in _UNREPLAYABLE_NESTED_ITEM_TYPES:
                list_changed = True
                continue
            if _strip_encrypted_recursive(item):
                changed = True
            kept.append(item)
        if list_changed:
            value[:] = kept
            changed = True
    return changed


def _sanitize_rollout_line(raw_line: bytes) -> bytes | None:
    """Return sanitized bytes if line changed, b'' to drop line, or None if unchanged."""
    stripped = raw_line.strip()
    if not stripped:
        return None
    needs_parse = (
        b'"session_meta"' in raw_line
        or b'"reasoning"' in raw_line
        or b'"compacted"' in raw_line
        or b'"compaction"' in raw_line
        or b"compaction_summary" in raw_line
        or b"compaction_response_id" in raw_line
        or b"creator_account_id" in raw_line
        or b"creator_user_id" in raw_line
        or b"encrypted_content" in raw_line
        or b"internal_chat_message_metadata_passthrough" in raw_line
    )
    if not needs_parse:
        return None
    try:
        obj = json.loads(stripped.decode("utf-8", errors="ignore"))
    except ValueError:
        return None
    if not isinstance(obj, dict):
        return None
    obj_type = obj.get("type")
    payload = obj.get("payload")
    line_changed = False
    if isinstance(payload, dict):
        if obj_type == "session_meta":
            for key in ("creator_user_id", "creator_account_id"):
                if key in payload:
                    del payload[key]
                    line_changed = True
            if "account_scoped" in payload and payload["account_scoped"] is not False:
                payload["account_scoped"] = False
                line_changed = True
        elif obj_type == "response_item":
            p_type = str(payload.get("type") or "")
            if p_type in _UNREPLAYABLE_RESPONSE_ITEM_TYPES:
                # Drop unverifiable reasoning/compaction shells outright so
                # Rustponses does not reject subsequent previous_response_id turns.
                return b""
            if _strip_encrypted_recursive(payload):
                line_changed = True
        elif obj_type == "compacted":
            if "compaction_response_id" in payload:
                del payload["compaction_response_id"]
                line_changed = True
            rh = payload.get("replacement_history")
            if isinstance(rh, list):
                new_rh: list[Any] = []
                rh_changed = False
                for item in rh:
                    if isinstance(item, dict) and str(item.get("type") or "") in _UNREPLAYABLE_RESPONSE_ITEM_TYPES:
                        rh_changed = True
                        continue
                    if _strip_encrypted_recursive(item):
                        rh_changed = True
                    new_rh.append(item)
                if rh_changed:
                    payload["replacement_history"] = new_rh
                    line_changed = True
            if _strip_encrypted_recursive(payload):
                line_changed = True
        elif _strip_encrypted_recursive(payload):
            line_changed = True
    if not line_changed:
        return None
    ending = b"\r\n" if raw_line.endswith(b"\r\n") else (b"\n" if raw_line.endswith(b"\n") else b"")
    return json.dumps(obj, ensure_ascii=False).encode("utf-8") + ending


def _sanitize_rollout_file_streaming(path: Path) -> bool:
    """Stream-sanitize a rollout JSONL in O(1) memory; returns True if rewritten."""
    tmp_name: str | None = None
    out_handle: Any = None
    try:
        with path.open("rb") as handle:
            while True:
                offset = handle.tell()
                raw_line = handle.readline()
                if not raw_line:
                    break
                replaced = _sanitize_rollout_line(raw_line)
                if replaced is not None:
                    if out_handle is None:
                        fd, tmp_name = tempfile.mkstemp(prefix=".rollout.", suffix=".tmp", dir=str(path.parent))
                        if os.name == "posix":
                            try:
                                os.fchmod(fd, 0o600)
                            except OSError:
                                pass
                        out_handle = os.fdopen(fd, "wb")
                        if offset > 0:
                            with path.open("rb") as prefix_handle:
                                remaining = offset
                                while remaining > 0:
                                    chunk = prefix_handle.read(min(65536, remaining))
                                    if not chunk:
                                        break
                                    out_handle.write(chunk)
                                    remaining -= len(chunk)
                    out_handle.write(replaced)
                elif out_handle is not None:
                    out_handle.write(raw_line)
        if out_handle is None or tmp_name is None:
            return False
        out_handle.flush()
        os.fsync(out_handle.fileno())
        out_handle.close()
        out_handle = None
        os.replace(tmp_name, path)
        tmp_name = None
        return True
    except Exception:
        if out_handle is not None:
            try:
                out_handle.close()
            except OSError:
                pass
        if tmp_name is not None:
            try:
                os.unlink(tmp_name)
            except OSError:
                pass
        raise


def sanitize_shared_codex_data(codex_home: Path, state: dict[str, Any]) -> dict[str, Any]:
    """Strip account-ownership IDs and encrypted reasoning blobs from shared data.

    Incremental for rollout JSONL files via state["shared"]["sanitized_rollouts"].
    """
    summary = {
        "rollouts_scanned": 0,
        "rollouts_sanitized": 0,
        "rollouts_skipped": 0,
        "threads_scrubbed": 0,
        "thread_items_scrubbed": 0,
        "db_rows_cleared": 0,
    }
    if not codex_home.is_dir():
        return summary

    # 1. SQLite cleanup & WAL checkpoint across all versioned DB files
    for state_db in _find_matching_files(codex_home, CODEX_STATE_DB_RE):
        try:
            conn = sqlite3.connect(str(state_db), timeout=5.0)
            try:
                if _table_exists(conn, "remote_control_enrollments"):
                    cur = conn.execute("DELETE FROM remote_control_enrollments")
                    summary["db_rows_cleared"] += max(0, cur.rowcount or 0)
                tcols = set(_table_columns(conn, "threads"))
                updates: list[str] = []
                conds: list[str] = []
                for col in ("creator_user_id", "creator_account_id"):
                    if col in tcols:
                        updates.append(f'"{col}" = NULL')
                        conds.append(f'"{col}" IS NOT NULL')
                if updates:
                    cur = conn.execute(
                        f"UPDATE threads SET {', '.join(updates)} WHERE {' OR '.join(conds)}"
                    )
                    summary["threads_scrubbed"] += max(0, cur.rowcount or 0)
                conn.commit()
                conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            finally:
                conn.close()
        except sqlite3.Error:
            pass

    codex_db = codex_home / "sqlite" / "codex.db"
    if codex_db.is_file():
        try:
            conn = sqlite3.connect(str(codex_db), timeout=5.0)
            try:
                for tbl in ("active_chat_turns", "live_visualization_suggestions"):
                    if _table_exists(conn, tbl):
                        cur = conn.execute(f'DELETE FROM "{tbl}"')
                        summary["db_rows_cleared"] += max(0, cur.rowcount or 0)
                acols = set(_table_columns(conn, "automations"))
                a_updates: list[str] = []
                a_conds: list[str] = []
                for col in ("account_id", "user_id", "installation_id"):
                    if col in acols:
                        a_updates.append(f'"{col}" = NULL')
                        a_conds.append(f'"{col}" IS NOT NULL')
                if a_updates:
                    cur = conn.execute(
                        f"UPDATE automations SET {', '.join(a_updates)} WHERE {' OR '.join(a_conds)}"
                    )
                    summary["db_rows_cleared"] += max(0, cur.rowcount or 0)
                conn.commit()
                conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            finally:
                conn.close()
        except sqlite3.Error:
            pass

    # Scrub reasoning encrypted_content from thread_history_*.sqlite display cache
    for th_db in _find_matching_files(codex_home, CODEX_THREAD_HISTORY_DB_RE):
        try:
            conn = sqlite3.connect(str(th_db), timeout=5.0)
            try:
                if _table_exists(conn, "thread_items"):
                    rows = conn.execute(
                        "SELECT thread_id, turn_id, item_id, item_json FROM thread_items "
                        "WHERE item_json LIKE '%encrypted_content%' "
                        "OR item_json LIKE '%internal_chat_message_metadata_passthrough%'"
                    ).fetchall()
                    to_update: list[tuple[str, str, str, str]] = []
                    for tid, turn_id, iid, raw_json in rows:
                        try:
                            parsed = json.loads(raw_json)
                        except (TypeError, ValueError):
                            continue
                        if not isinstance(parsed, dict):
                            continue
                        item_type = str(parsed.get("type") or "").lower()
                        if item_type in _UNREPLAYABLE_RESPONSE_ITEM_TYPES:
                            changed = _strip_reasoning_secrets_from_dict(parsed)
                        else:
                            changed = _strip_encrypted_recursive(parsed)
                        if changed:
                            to_update.append((json.dumps(parsed, ensure_ascii=False), tid, turn_id, iid))
                    if to_update:
                        conn.executemany(
                            "UPDATE thread_items SET item_json = ? WHERE thread_id = ? AND turn_id = ? AND item_id = ?",
                            to_update,
                        )
                        summary["thread_items_scrubbed"] += len(to_update)
                conn.commit()
                conn.execute("PRAGMA wal_checkpoint(TRUNCATE)")
            finally:
                conn.close()
        except sqlite3.Error:
            pass

    for pattern in (CODEX_TURN_METADATA_DB_RE, CODEX_MEMORIES_DB_RE):
        for db_path in _find_matching_files(codex_home, pattern):
            _wal_checkpoint(db_path, vacuum=False)

    # 2. Incremental streaming rollout JSONL sanitization
    shared_meta = state.setdefault("shared", {})
    cache: dict[str, list[int]] = shared_meta.setdefault("sanitized_rollouts", {})
    if int(shared_meta.get("sanitizer_version") or 0) != ROLLOUT_SANITIZER_VERSION:
        cache.clear()
        shared_meta["sanitizer_version"] = ROLLOUT_SANITIZER_VERSION
    sessions_dir = codex_home / "sessions"
    if not sessions_dir.is_dir():
        return summary

    live_relpaths: set[str] = set()
    for path in sorted(sessions_dir.rglob("*.jsonl")):
        if not path.is_file() or path.is_symlink():
            continue
        rel = path.relative_to(codex_home).as_posix()
        live_relpaths.add(rel)
        try:
            st = path.stat()
        except OSError:
            continue
        sig = [int(st.st_mtime_ns), int(st.st_size)]
        if cache.get(rel) == sig:
            summary["rollouts_skipped"] += 1
            continue

        summary["rollouts_scanned"] += 1
        try:
            modified = _sanitize_rollout_file_streaming(path)
        except Exception:
            continue

        if modified:
            try:
                os.utime(path, ns=(st.st_atime_ns, st.st_mtime_ns))
            except OSError:
                pass
            try:
                st2 = path.stat()
                cache[rel] = [int(st2.st_mtime_ns), int(st2.st_size)]
            except OSError:
                cache[rel] = sig
            summary["rollouts_sanitized"] += 1
        else:
            cache[rel] = sig

    # Drop cache entries for deleted rollouts
    stale_keys = [k for k in cache if k not in live_relpaths]
    for k in stale_keys:
        del cache[k]

    return summary


def _merge_tree_move(src_dir: Path, dst_dir: Path, keep_larger: bool = True) -> int:
    """Move files from src_dir into dst_dir without extra disk copies."""
    if not src_dir.is_dir() or src_dir.is_symlink():
        return 0
    _ensure_private_dir(dst_dir)
    moved = 0
    for root, dirs, files in os.walk(src_dir, topdown=False):
        root_p = Path(root)
        rel_dir = root_p.relative_to(src_dir)
        target_parent = dst_dir / rel_dir
        _ensure_private_dir(target_parent)
        for fname in files:
            src_file = root_p / fname
            dst_file = target_parent / fname
            if src_file.is_symlink():
                try:
                    src_file.unlink()
                except OSError:
                    pass
                continue
            if not dst_file.exists():
                _rename_path(src_file, dst_file)
                moved += 1
            elif src_file.name == "pasted-text-attachments.json" and dst_file.is_file():
                try:
                    dst_data = json.loads(dst_file.read_text(encoding="utf-8"))
                    src_data = json.loads(src_file.read_text(encoding="utf-8"))
                    if isinstance(dst_data, dict) and isinstance(src_data, dict):
                        merged = {**src_data, **dst_data}
                        _atomic_write_json(dst_file, merged)
                    elif isinstance(dst_data, list) and isinstance(src_data, list):
                        existing = {json.dumps(x, sort_keys=True, ensure_ascii=False) for x in dst_data}
                        for x in src_data:
                            sig = json.dumps(x, sort_keys=True, ensure_ascii=False)
                            if sig not in existing:
                                dst_data.append(x)
                                existing.add(sig)
                        dst_file.write_text(json.dumps(dst_data, ensure_ascii=False, indent=2), encoding="utf-8")
                except (OSError, ValueError):
                    pass
                try:
                    src_file.unlink()
                except OSError:
                    pass
            else:
                try:
                    if keep_larger and src_file.stat().st_size > dst_file.stat().st_size:
                        dst_file.unlink()
                        _rename_path(src_file, dst_file)
                        moved += 1
                    else:
                        src_file.unlink()
                except OSError:
                    pass
        for dname in dirs:
            dpath = root_p / dname
            try:
                if dpath.is_dir() and not any(dpath.iterdir()):
                    dpath.rmdir()
            except OSError:
                pass
    try:
        if src_dir.is_dir() and not any(src_dir.iterdir()):
            src_dir.rmdir()
    except OSError:
        pass
    return moved


def _merge_session_index(src_file: Path, dst_file: Path) -> int:
    """Merge session_index.jsonl records deduplicated by id, keeping newest updated_at."""
    if not src_file.is_file():
        return 0
    by_id: dict[str, dict[str, Any]] = {}
    passthrough: list[str] = []

    def _ingest(fp: Path) -> None:
        if not fp.is_file():
            return
        try:
            with fp.open("r", encoding="utf-8", errors="ignore") as handle:
                for line in handle:
                    stripped = line.strip()
                    if not stripped:
                        continue
                    try:
                        obj = json.loads(stripped)
                    except ValueError:
                        passthrough.append(stripped)
                        continue
                    if not isinstance(obj, dict) or not obj.get("id"):
                        passthrough.append(stripped)
                        continue
                    sid = str(obj["id"])
                    prev = by_id.get(sid)
                    if prev is None or str(obj.get("updated_at") or "") >= str(prev.get("updated_at") or ""):
                        by_id[sid] = obj
        except OSError:
            pass

    _ingest(dst_file)
    before = len(by_id)
    _ingest(src_file)
    added = len(by_id) - before

    records = sorted(by_id.values(), key=lambda r: str(r.get("updated_at") or ""))
    _ensure_private_dir(dst_file.parent)
    fd, tmp_name = tempfile.mkstemp(prefix=".sidx.", suffix=".tmp", dir=str(dst_file.parent))
    try:
        if os.name == "posix":
            try:
                os.fchmod(fd, 0o600)
            except OSError:
                pass
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            for rec in records:
                handle.write(json.dumps(rec, ensure_ascii=False) + "\n")
            for raw in passthrough:
                handle.write(raw + "\n")
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_name, dst_file)
    except Exception:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise
    return added


def _copy_table_rows(
    src_conn: sqlite3.Connection,
    dst_conn: sqlite3.Connection,
    table: str,
    transform: Callable[[dict[str, Any]], dict[str, Any] | None] | None = None,
) -> int:
    src_cols = _table_columns(src_conn, table)
    dst_cols = _table_columns(dst_conn, table)
    if not src_cols or not dst_cols:
        return 0
    common = [c for c in src_cols if c in dst_cols]
    if not common:
        return 0
    sel_sql = f"SELECT {', '.join(chr(34)+c+chr(34) for c in common)} FROM \"{table}\""
    ins_sql = (
        f"INSERT OR IGNORE INTO \"{table}\" "
        f"({', '.join(chr(34)+c+chr(34) for c in common)}) "
        f"VALUES ({', '.join('?' for _ in common)})"
    )
    before = dst_conn.execute(f'SELECT COUNT(*) FROM "{table}"').fetchone()[0]
    rows = src_conn.execute(sel_sql).fetchall()
    batch: list[tuple[Any, ...]] = []
    for row in rows:
        if transform is not None:
            rec = dict(zip(common, row))
            updated = transform(rec)
            if updated is None:
                continue
            batch.append(tuple(updated[c] for c in common))
        else:
            batch.append(row)
    if batch:
        dst_conn.executemany(ins_sql, batch)
    after = dst_conn.execute(f'SELECT COUNT(*) FROM "{table}"').fetchone()[0]
    return max(0, int(after) - int(before))


def _load_project_roots_map(conn: sqlite3.Connection) -> tuple[dict[str, tuple[str, ...]], dict[tuple[str, ...], str]]:
    id_to_roots: dict[str, tuple[str, ...]] = {}
    roots_to_id: dict[tuple[str, ...], str] = {}
    if not (_table_exists(conn, "projects") and _table_exists(conn, "project_roots")):
        return id_to_roots, roots_to_id
    by_proj: dict[str, list[str]] = {}
    pr_cols = _table_columns(conn, "project_roots")
    if "project_id" not in pr_cols or "path" not in pr_cols:
        return id_to_roots, roots_to_id
    order_sql = "ORDER BY project_id, position" if "position" in pr_cols else "ORDER BY project_id"
    for pid, path in conn.execute(f"SELECT project_id, path FROM project_roots {order_sql}"):
        by_proj.setdefault(str(pid), []).append(str(path))
    for (pid,) in conn.execute("SELECT id FROM projects"):
        pid_s = str(pid)
        key = tuple(sorted(set(by_proj.get(pid_s, []))))
        id_to_roots[pid_s] = key
        if key and key not in roots_to_id:
            roots_to_id[key] = pid_s
    return id_to_roots, roots_to_id


def _merge_state_db(src_db: Path, dst_db: Path) -> tuple[dict[str, str], int, int]:
    """Merge state_5.sqlite deduplicating projects by root paths and sections by name.

    Returns (project_id_map, threads_added, projects_deduped).
    """
    if not src_db.is_file():
        return {}, 0, 0
    if not dst_db.is_file():
        _copy_validated_sqlite(src_db, dst_db)
        return {}, 0, 0

    _wal_checkpoint(src_db, vacuum=False)
    _wal_checkpoint(dst_db, vacuum=False)
    proj_map: dict[str, str] = {}
    sec_map: dict[str, str] = {}
    projects_deduped = 0
    threads_added = 0

    src_conn = sqlite3.connect(_sqlite_ro_uri(src_db), uri=True)
    dst_conn = sqlite3.connect(str(dst_db), timeout=10.0)
    try:
        dst_conn.execute("PRAGMA foreign_keys = OFF")
        dst_conn.execute("BEGIN")

        # 1. Projects deduplication by root paths tuple
        _, dst_roots_to_id = _load_project_roots_map(dst_conn)
        if _table_exists(src_conn, "projects") and _table_exists(dst_conn, "projects"):
            src_id_to_roots, _ = _load_project_roots_map(src_conn)
            proj_cols_src = _table_columns(src_conn, "projects")
            proj_cols_dst = _table_columns(dst_conn, "projects")
            p_common = [c for c in proj_cols_src if c in proj_cols_dst]
            if "id" in p_common:
                rows = src_conn.execute(
                    f"SELECT {', '.join(chr(34)+c+chr(34) for c in p_common)} FROM projects"
                ).fetchall()
                for row in rows:
                    rec = dict(zip(p_common, row))
                    src_pid = str(rec["id"])
                    rkey = src_id_to_roots.get(src_pid, ())
                    if rkey and rkey in dst_roots_to_id:
                        proj_map[src_pid] = dst_roots_to_id[rkey]
                        if proj_map[src_pid] != src_pid:
                            projects_deduped += 1
                    else:
                        ins_sql = (
                            f"INSERT OR IGNORE INTO projects ({', '.join(chr(34)+c+chr(34) for c in p_common)}) "
                            f"VALUES ({', '.join('?' for _ in p_common)})"
                        )
                        dst_conn.execute(ins_sql, row)
                        proj_map[src_pid] = src_pid
                        if rkey:
                            dst_roots_to_id[rkey] = src_pid
                        if _table_exists(src_conn, "project_roots") and _table_exists(dst_conn, "project_roots"):
                            pr_src_cols = _table_columns(src_conn, "project_roots")
                            pr_dst_cols = _table_columns(dst_conn, "project_roots")
                            pr_common = [c for c in pr_src_cols if c in pr_dst_cols]
                            if "project_id" in pr_common and pr_common:
                                pr_cols_sql = ", ".join(f'"{c}"' for c in pr_common)
                                pr_ph = ", ".join("?" for _ in pr_common)
                                pr_rows = src_conn.execute(
                                    f'SELECT {pr_cols_sql} FROM "project_roots" WHERE "project_id" = ?',
                                    (src_pid,),
                                ).fetchall()
                                if pr_rows:
                                    dst_conn.executemany(
                                        f'INSERT OR IGNORE INTO "project_roots" ({pr_cols_sql}) VALUES ({pr_ph})',
                                        pr_rows,
                                    )
                        if _table_exists(src_conn, "project_idempotency_keys") and _table_exists(dst_conn, "project_idempotency_keys"):
                            ik_src_cols = _table_columns(src_conn, "project_idempotency_keys")
                            ik_dst_cols = _table_columns(dst_conn, "project_idempotency_keys")
                            ik_common = [c for c in ik_src_cols if c in ik_dst_cols]
                            if "project_id" in ik_common and ik_common:
                                ik_cols_sql = ", ".join(f'"{c}"' for c in ik_common)
                                ik_ph = ", ".join("?" for _ in ik_common)
                                ik_rows = src_conn.execute(
                                    f'SELECT {ik_cols_sql} FROM "project_idempotency_keys" WHERE "project_id" = ?',
                                    (src_pid,),
                                ).fetchall()
                                if ik_rows:
                                    dst_conn.executemany(
                                        f'INSERT OR IGNORE INTO "project_idempotency_keys" ({ik_cols_sql}) VALUES ({ik_ph})',
                                        ik_rows,
                                    )

        # 2. Thread sections dedup by name
        if _table_exists(src_conn, "thread_sections") and _table_exists(dst_conn, "thread_sections"):
            dst_sec_by_name: dict[str, str] = {}
            for sid, sname in dst_conn.execute("SELECT id, name FROM thread_sections"):
                dst_sec_by_name[str(sname).strip().lower()] = str(sid)
            s_common = [c for c in _table_columns(src_conn, "thread_sections") if c in _table_columns(dst_conn, "thread_sections")]
            if "id" in s_common and "name" in s_common:
                rows = src_conn.execute(
                    f"SELECT {', '.join(chr(34)+c+chr(34) for c in s_common)} FROM thread_sections"
                ).fetchall()
                for row in rows:
                    rec = dict(zip(s_common, row))
                    sid = str(rec["id"])
                    name_key = str(rec["name"]).strip().lower()
                    if name_key in dst_sec_by_name:
                        sec_map[sid] = dst_sec_by_name[name_key]
                    else:
                        ins_sql = (
                            f"INSERT OR IGNORE INTO thread_sections ({', '.join(chr(34)+c+chr(34) for c in s_common)}) "
                            f"VALUES ({', '.join('?' for _ in s_common)})"
                        )
                        dst_conn.execute(ins_sql, row)
                        sec_map[sid] = sid
                        dst_sec_by_name[name_key] = sid

        # 3. Threads (remap project_id / thread_section_id and scrub creator ids)
        def _remap_thread(rec: dict[str, Any]) -> dict[str, Any]:
            if "project_id" in rec and rec["project_id"] is not None:
                rec["project_id"] = proj_map.get(str(rec["project_id"]), rec["project_id"])
            if "thread_section_id" in rec and rec["thread_section_id"] is not None:
                rec["thread_section_id"] = sec_map.get(str(rec["thread_section_id"]), rec["thread_section_id"])
            if "creator_user_id" in rec:
                rec["creator_user_id"] = None
            if "creator_account_id" in rec:
                rec["creator_account_id"] = None
            return rec

        threads_added = _copy_table_rows(src_conn, dst_conn, "threads", transform=_remap_thread)

        # 4. Auxiliary thread tables
        for tbl in (
            "thread_read_receipts",
            "thread_attachments",
            "thread_dynamic_tools",
            "thread_spawn_edges",
            "guardian_review_feedback",
        ):
            _copy_table_rows(src_conn, dst_conn, tbl)

        dst_conn.commit()
    except Exception:
        dst_conn.rollback()
        raise
    finally:
        src_conn.close()
        dst_conn.close()
    return proj_map, threads_added, projects_deduped


def _merge_generic_sqlite(src_db: Path, dst_db: Path, tables: tuple[str, ...]) -> int:
    if not src_db.is_file():
        return 0
    if not dst_db.is_file():
        _copy_validated_sqlite(src_db, dst_db)
        return 0
    _wal_checkpoint(src_db, vacuum=False)
    _wal_checkpoint(dst_db, vacuum=False)
    added = 0
    src_conn = sqlite3.connect(_sqlite_ro_uri(src_db), uri=True)
    dst_conn = sqlite3.connect(str(dst_db), timeout=10.0)
    try:
        dst_conn.execute("PRAGMA foreign_keys = OFF")
        dst_conn.execute("BEGIN")
        for tbl in tables:
            added += _copy_table_rows(src_conn, dst_conn, tbl)
        dst_conn.commit()
    except Exception:
        dst_conn.rollback()
        raise
    finally:
        src_conn.close()
        dst_conn.close()
    return added


def _merge_turn_metadata_db(src_db: Path, dst_db: Path) -> int:
    if not src_db.is_file():
        return 0
    if not dst_db.is_file():
        _copy_validated_sqlite(src_db, dst_db)
        return 0
    _wal_checkpoint(src_db, vacuum=False)
    _wal_checkpoint(dst_db, vacuum=False)
    added_turns = 0
    src_conn = sqlite3.connect(_sqlite_ro_uri(src_db), uri=True)
    dst_conn = sqlite3.connect(str(dst_db), timeout=10.0)
    try:
        if not (_table_exists(src_conn, "turns") and _table_exists(dst_conn, "turns")):
            return 0
        t_src_cols = _table_columns(src_conn, "turns")
        t_dst_cols = _table_columns(dst_conn, "turns")
        t_common = [c for c in t_src_cols if c in t_dst_cols and c != "id"]
        if "id" not in t_src_cols or "rollout" not in t_common or "turn_id" not in t_common:
            return 0
        t_sel_cols = ["id", *t_common]
        t_sel_sql = ", ".join(f'"{c}"' for c in t_sel_cols)
        t_ins_sql = ", ".join(f'"{c}"' for c in t_common)
        t_ph = ", ".join("?" for _ in t_common)
        has_facts = _table_exists(src_conn, "facts") and _table_exists(dst_conn, "facts")
        f_common: list[str] = []
        f_sel_sql = ""
        f_ins_sql = ""
        f_ph = ""
        if has_facts:
            f_src_cols = _table_columns(src_conn, "facts")
            f_dst_cols = _table_columns(dst_conn, "facts")
            f_common = [c for c in f_src_cols if c in f_dst_cols and c != "turn"]
            if "turn" in f_src_cols and "turn" in f_dst_cols and f_common:
                f_sel_sql = ", ".join(f'"{c}"' for c in f_common)
                f_ins_sql = ", ".join(f'"{c}"' for c in ["turn", *f_common])
                f_ph = ", ".join("?" for _ in ["turn", *f_common])
            else:
                has_facts = False

        dst_conn.execute("BEGIN")
        turn_rows = src_conn.execute(f'SELECT {t_sel_sql} FROM "turns"').fetchall()
        for row in turn_rows:
            src_id = row[0]
            rec = dict(zip(t_common, row[1:]))
            existing = dst_conn.execute(
                'SELECT "id" FROM "turns" WHERE "rollout" = ? AND "turn_id" = ?',
                (rec["rollout"], rec["turn_id"]),
            ).fetchone()
            if existing is not None:
                continue
            cur = dst_conn.execute(
                f'INSERT INTO "turns" ({t_ins_sql}) VALUES ({t_ph})',
                tuple(rec[c] for c in t_common),
            )
            new_turn_pk = cur.lastrowid
            added_turns += 1
            if has_facts and new_turn_pk is not None:
                facts = src_conn.execute(
                    f'SELECT {f_sel_sql} FROM "facts" WHERE "turn" = ?',
                    (src_id,),
                ).fetchall()
                if facts:
                    dst_conn.executemany(
                        f'INSERT OR IGNORE INTO "facts" ({f_ins_sql}) VALUES ({f_ph})',
                        [(new_turn_pk, *f) for f in facts],
                    )
        dst_conn.commit()
    except Exception:
        dst_conn.rollback()
        raise
    finally:
        src_conn.close()
        dst_conn.close()
    return added_turns


def _merge_codex_catalog_db(src_db: Path, dst_db: Path, proj_map: dict[str, str]) -> int:
    if not src_db.is_file():
        return 0
    if not dst_db.is_file():
        _copy_validated_sqlite(src_db, dst_db)
        return 0
    _wal_checkpoint(src_db, vacuum=False)
    _wal_checkpoint(dst_db, vacuum=False)
    added = 0
    src_conn = sqlite3.connect(_sqlite_ro_uri(src_db), uri=True)
    dst_conn = sqlite3.connect(str(dst_db), timeout=10.0)
    try:
        dst_conn.execute("PRAGMA foreign_keys = OFF")
        dst_conn.execute("BEGIN")
        _copy_table_rows(src_conn, dst_conn, "local_thread_catalog_hosts")

        def _remap_catalog(rec: dict[str, Any]) -> dict[str, Any]:
            if "project_id" in rec and rec["project_id"] is not None:
                rec["project_id"] = proj_map.get(str(rec["project_id"]), rec["project_id"])
            return rec

        added = _copy_table_rows(src_conn, dst_conn, "local_thread_catalog", transform=_remap_catalog)
        if added > 0 and _table_exists(dst_conn, "local_thread_catalog_metadata"):
            dst_conn.execute(
                "UPDATE local_thread_catalog_metadata SET catalog_revision = catalog_revision + 1 WHERE id = 1"
            )
        dst_conn.commit()
    except Exception:
        dst_conn.rollback()
        raise
    finally:
        src_conn.close()
        dst_conn.close()
    return added


def _create_meta_backup(backups_dir: Path, sources: list[tuple[str, Path]]) -> Path | None:
    """Create a tiny gzipped backup of metadata DBs/configs before merging."""
    _ensure_private_dir(backups_dir)
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    out_path = backups_dir / f"pre-merge-{stamp}.tar.gz"
    added_any = False
    try:
        with tarfile.open(out_path, "w:gz") as tf:
            for label, codex_home in sources:
                if not codex_home.is_dir():
                    continue
                for rel in BACKUP_META_FILES:
                    fp = codex_home / rel
                    if fp.is_file() and not fp.is_symlink():
                        tf.add(fp, arcname=f"{label}/{rel}")
                        added_any = True
        if not added_any:
            try:
                out_path.unlink()
            except OSError:
                pass
            return None
        return out_path
    except OSError:
        try:
            if out_path.exists():
                out_path.unlink()
        except OSError:
            pass
        return None


def _prune_old_backups(backups_dir: Path, keep: int = 3) -> int:
    if not backups_dir.is_dir():
        return 0
    files = sorted(backups_dir.glob("pre-merge-*.tar.gz"), key=lambda p: p.stat().st_mtime, reverse=True)
    freed = 0
    for old in files[keep:]:
        freed += _remove_path(old)
    return freed


def _prune_profile_transient(
    codex_home: Path | None = None,
    config_codex: Path | None = None,
    state_codex: Path | None = None,
) -> dict[str, int]:
    """Delete pure debug logs, crash dumps, and Chromium caches from one slot set."""
    freed_logs = 0
    freed_browser = 0
    if codex_home and codex_home.is_dir():
        try:
            for entry in list(codex_home.iterdir()):
                if _is_prunable_codex_entry(entry.name):
                    freed_logs += _remove_path(entry)
        except OSError:
            pass
    if state_codex and state_codex.is_dir():
        for entry in list(state_codex.iterdir()):
            freed_logs += _remove_path(entry)
    if config_codex and config_codex.is_dir():
        for name in CONFIG_CODEX_PRUNABLE_TOP:
            freed_browser += _remove_path(config_codex / name)
        ddef = config_codex / "Default"
        if ddef.is_dir():
            for sub in CONFIG_CODEX_PRUNABLE_DEFAULT_SUBS:
                freed_browser += _remove_path(ddef / sub)
        sock = config_codex / "artifact-sessions" / "store" / ".owner.sock"
        if sock.exists() or sock.is_symlink():
            _remove_path(sock)
    return {"logs": freed_logs, "browser_cache": freed_browser}


# ---------------------------------------------------------------------------
# Runtime process / service / version hooks
# ---------------------------------------------------------------------------

def _default_is_service_active(unit: str) -> bool:
    if os.name != "posix" or not shutil.which("systemctl"):
        return False
    try:
        res = subprocess.run(
            ["systemctl", "is-active", "--quiet", unit],
            capture_output=True,
            timeout=5,
            check=False,
        )
        return res.returncode == 0
    except OSError:
        return False


def _default_stop_service(unit: str) -> None:
    if os.name != "posix" or not shutil.which("systemctl"):
        return
    cmd = ["systemctl", "stop", unit]
    if os.geteuid() != 0 and shutil.which("sudo"):
        cmd = ["sudo", "-n", *cmd]
    res = subprocess.run(cmd, capture_output=True, text=True, timeout=20, check=False)
    if res.returncode != 0 and _default_is_service_active(unit):
        detail = (res.stderr or res.stdout or "").strip()
        raise SwitchError(f"无法停止运行中的 Codex 服务：{detail or 'systemctl stop 失败'}")


def _default_find_codex_pids() -> list[int]:
    """Find running Codex desktop or app-server processes owned by the current user."""
    if os.name != "posix":
        return []
    proc_root = Path("/proc")
    if not proc_root.is_dir():
        return []
    my_uid = os.getuid()
    my_pid = os.getpid()
    found: list[int] = []
    for entry in proc_root.iterdir():
        if not entry.name.isdigit():
            continue
        pid = int(entry.name)
        if pid == my_pid:
            continue
        try:
            if entry.stat().st_uid != my_uid:
                continue
            raw_cmd = (entry / "cmdline").read_bytes()
        except OSError:
            continue
        if not raw_cmd:
            continue
        parts = [p.decode("utf-8", errors="ignore") for p in raw_cmd.split(b"\x00") if p]
        if not parts:
            continue
        exe = parts[0]
        joined = " ".join(parts)
        is_codex_desktop = (
            (exe.startswith("/usr/lib/chatgpt/") and not exe.startswith("/usr/lib/chatgpt/resources/codex"))
            or ("/usr/lib/chatgpt/resources/codex" in exe and ("app-server" in joined or "exec-server" in joined))
            or "/.config/Codex/artifact-sessions/" in joined
        )
        if is_codex_desktop:
            found.append(pid)
    return sorted(found)


def _default_terminate_pids(pids: list[int]) -> None:
    for pid in pids:
        try:
            os.kill(pid, signal.SIGTERM)
        except (ProcessLookupError, PermissionError):
            continue


def _default_apt_clean() -> int:
    if os.name != "posix" or not shutil.which("apt-get"):
        return 0
    archives = Path("/var/cache/apt/archives")
    before = dir_size_bytes(archives) if archives.is_dir() else 0
    cmd = ["apt-get", "clean"]
    if os.geteuid() != 0 and shutil.which("sudo"):
        cmd = ["sudo", "-n", *cmd]
    res = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False)
    if res.returncode != 0:
        return 0
    after = dir_size_bytes(archives) if archives.is_dir() else 0
    return max(0, before - after)


def _find_codex_apt_source_file(sources_dir: Path = Path("/etc/apt/sources.list.d")) -> Path | None:
    if not sources_dir.is_dir():
        return None
    try:
        entries = sorted(sources_dir.iterdir(), key=lambda p: p.name)
    except OSError:
        return None
    for entry in entries:
        if not entry.is_file():
            continue
        if not (entry.name.endswith(".sources") or entry.name.endswith(".list")):
            continue
        if "desktop-app-6f00924579d61bd1906bb521" in entry.name:
            return entry
        try:
            text = entry.read_text(encoding="utf-8", errors="ignore")
        except OSError:
            continue
        if "persistent.oaistatic.com" in text or "desktop-app-6f00924579d61bd1906bb521" in text:
            return entry
    return None


def _default_app_version_info(refresh_apt: bool, app_id: str, desktop_apps_lib: Path) -> dict[str, Any]:
    info: dict[str, Any] = {
        "installed": "",
        "candidate": "",
        "update_available": False,
        "refreshed": False,
        "error": "",
    }
    if os.name != "posix":
        return info

    c_env = {**os.environ, "LC_ALL": "C", "LANG": "C"}

    if shutil.which("dpkg-query"):
        try:
            res = subprocess.run(
                ["dpkg-query", "-W", "-f=${Version}", "chatgpt"],
                capture_output=True,
                text=True,
                timeout=5,
                check=False,
                env=c_env,
            )
            if res.returncode == 0:
                info["installed"] = res.stdout.strip()
        except OSError:
            pass

    if not info["installed"]:
        rec_path = desktop_apps_lib / app_id / "app.json"
        if rec_path.is_file():
            try:
                rec = json.loads(rec_path.read_text(encoding="utf-8"))
                info["installed"] = str(rec.get("version") or "").strip()
            except (OSError, ValueError):
                pass

    if refresh_apt and shutil.which("apt-get"):
        source_file = _find_codex_apt_source_file()
        if source_file is None:
            info["error"] = "未检测到 Codex 官方 APT 源，请先通过应用商店安装或修复 Codex"
        else:
            cmd = [
                "apt-get",
                "update",
                "-o",
                f"Dir::Etc::sourcelist={source_file}",
                "-o",
                "Dir::Etc::sourceparts=-",
                "-o",
                "APT::Get::List-Cleanup=0",
            ]
            if os.geteuid() != 0 and shutil.which("sudo"):
                cmd = ["sudo", "-n", *cmd]
            try:
                upd = subprocess.run(cmd, capture_output=True, text=True, timeout=30, check=False, env=c_env)
                if upd.returncode == 0:
                    info["refreshed"] = True
                else:
                    info["error"] = (upd.stderr or upd.stdout or "").strip()[:180]
            except Exception as exc:
                info["error"] = str(exc)[:180]

    if shutil.which("apt-cache"):
        try:
            pol = subprocess.run(
                ["apt-cache", "policy", "chatgpt"],
                capture_output=True,
                text=True,
                timeout=5,
                check=False,
                env=c_env,
            )
            if pol.returncode == 0:
                for line in pol.stdout.splitlines():
                    s = line.strip()
                    if s.startswith("Candidate:"):
                        cand = s.split(":", 1)[1].strip()
                        if cand and cand != "(none)":
                            info["candidate"] = cand
                        break
        except OSError:
            pass

    inst = info["installed"]
    cand = info["candidate"]
    if inst and cand and shutil.which("dpkg"):
        try:
            cmp_res = subprocess.run(
                ["dpkg", "--compare-versions", cand, "gt", inst],
                capture_output=True,
                timeout=5,
                check=False,
                env=c_env,
            )
            info["update_available"] = cmp_res.returncode == 0
        except OSError:
            info["update_available"] = cand != inst
    return info


def _estimate_apt_archive_bytes() -> int:
    archives = Path("/var/cache/apt/archives")
    if not archives.is_dir():
        return 0
    total = 0
    try:
        for entry in archives.iterdir():
            if entry.is_file() and entry.suffix == ".deb":
                try:
                    total += entry.stat().st_size
                except OSError:
                    continue
    except OSError:
        return 0
    return total


def _is_pid_alive(pid: int, *, require_same_uid: bool = False) -> bool:
    if pid <= 1:
        return False
    if os.name == "posix":
        try:
            st = Path(f"/proc/{pid}").stat()
        except OSError:
            return False
        if require_same_uid and st.st_uid != os.getuid():
            return False
        return True
    try:
        os.kill(pid, 0)
        return True
    except OSError:
        return False


def is_codex_actively_generating(codex_home: Path, active_window_sec: float = 15.0) -> bool:
    """Detect whether Codex appears to be mid-turn (thread locks or recent writes)."""
    if not codex_home.is_dir():
        return False
    locks_dir = codex_home / "thread-writer-locks"
    now = time.time()
    if locks_dir.is_dir():
        try:
            for entry in locks_dir.iterdir():
                if not entry.is_file():
                    continue
                try:
                    content = entry.read_text(encoding="utf-8", errors="ignore").strip()
                except OSError:
                    continue
                if content:
                    pid = 0
                    try:
                        data = json.loads(content)
                        if isinstance(data, dict):
                            pid = int(data.get("pid") or 0)
                        elif isinstance(data, int) and not isinstance(data, bool):
                            pid = data
                    except (ValueError, TypeError):
                        if re.fullmatch(r"\d{1,7}", content):
                            pid = int(content)
                    if pid > 1 and _is_pid_alive(pid, require_same_uid=True):
                        return True
                try:
                    if (now - entry.stat().st_mtime) < 120.0 and entry.stat().st_size > 0:
                        return True
                except OSError:
                    continue
        except OSError:
            pass

    sessions_dir = codex_home / "sessions"
    if sessions_dir.is_dir() and active_window_sec > 0:
        try:
            files = glob.glob(str(sessions_dir / "**" / "*.jsonl"), recursive=True)
            files.sort(key=lambda p: os.path.getmtime(p) if os.path.exists(p) else 0, reverse=True)
            for fp in files[:3]:
                if (now - os.path.getmtime(fp)) <= active_window_sec:
                    return True
        except OSError:
            pass
    return False


# ---------------------------------------------------------------------------
# Locking and atomic move primitives
# ---------------------------------------------------------------------------

class _FileLock:
    """Exclusive flock guard around state mutations with timeout."""

    def __init__(self, path: Path, timeout_sec: float = 30.0) -> None:
        self.path = path
        self.timeout_sec = timeout_sec
        self._fd: int | None = None

    def __enter__(self) -> "_FileLock":
        _ensure_private_dir(self.path.parent)
        fd = os.open(str(self.path), os.O_CREAT | os.O_RDWR, 0o600)
        try:
            if fcntl is not None:
                deadline = time.monotonic() + max(0.5, self.timeout_sec)
                while True:
                    try:
                        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                        break
                    except BlockingIOError:
                        if time.monotonic() >= deadline:
                            raise SwitchError("等待账号切换锁超时，可能有另一项操作正在进行，请稍后重试。")
                        time.sleep(0.05)
            self._fd = fd
        except BaseException:
            try:
                os.close(fd)
            except OSError:
                pass
            raise
        return self

    def __exit__(self, exc_type: Any, exc: Any, tb: Any) -> None:
        if self._fd is not None:
            if fcntl is not None:
                try:
                    fcntl.flock(self._fd, fcntl.LOCK_UN)
                except OSError:
                    pass
            try:
                os.close(self._fd)
            finally:
                self._fd = None


def _rename_path(src: Path, dst: Path) -> None:
    """Atomically move directory/file on same filesystem; fallback if EXDEV."""
    _ensure_private_dir(dst.parent)
    try:
        os.rename(src, dst)
    except OSError as exc:
        if exc.errno != errno.EXDEV:
            raise
        shutil.move(str(src), str(dst))


def _move_private_entries(
    src_dir: Path,
    dst_dir: Path,
    slot: str,
    data_mode: str,
    static_names: frozenset[str] = frozenset(),
    *,
    is_activating: bool = False,
) -> None:
    """Move non-shared private entries between live and profile slot directories."""
    _ensure_private_dir(dst_dir)
    if not src_dir.is_dir():
        return
    for entry in list(src_dir.iterdir()):
        name = entry.name
        if _is_shared_entry(name, slot, data_mode):
            if is_activating:
                dst = dst_dir / name
                if dst.exists() or dst.is_symlink():
                    # Live already owns the canonical static copy -> drop stale duplicate.
                    # Never delete unmerged user data (light/full shared entries).
                    if name in static_names:
                        _remove_path(entry)
                else:
                    # Live lacks the shared entry -> promote from target slot.
                    _rename_path(entry, dst)
            continue

        dst = dst_dir / name
        if dst.exists() or dst.is_symlink():
            if is_activating and name in static_names:
                _remove_path(entry)
                continue
            raise SwitchError(
                f"检测到条目 {name} 同时存在于 {src_dir} 与 {dst_dir}，已中止切换以防覆盖。"
            )
        _rename_path(entry, dst)


def _check_private_conflicts(src_dir: Path, dst_dir: Path, slot: str, data_mode: str) -> None:
    if not src_dir.is_dir() or not dst_dir.is_dir():
        return
    for entry in src_dir.iterdir():
        if _is_shared_entry(entry.name, slot, data_mode):
            continue
        dst = dst_dir / entry.name
        if dst.exists() or dst.is_symlink():
            raise SwitchError(
                f"检测到冲突条目 {entry.name} 同时存在于激活位置与备份位置，已中止以防覆盖。"
            )


def _parse_bool_flag(value: Any) -> bool:
    if isinstance(value, bool):
        return value
    s = str(value).strip().lower()
    if s in ("1", "true", "on", "yes", "enable", "enabled"):
        return True
    if s in ("0", "false", "off", "no", "disable", "disabled"):
        return False
    raise SwitchError(f"无法识别的布尔值：{value}")


# ---------------------------------------------------------------------------
# Main ProfileManager
# ---------------------------------------------------------------------------

class ProfileManager:
    """Process-safe manager for isolated/shared Codex profiles, quotas, and disk hygiene."""

    def __init__(self, config: SwitchConfig | None = None) -> None:
        self.cfg = config or SwitchConfig()

    def _is_service_active(self) -> bool:
        fn = self.cfg.is_service_active_fn or _default_is_service_active
        return bool(fn(self.cfg.service_unit))

    def _stop_service(self) -> None:
        fn = self.cfg.stop_service_fn or _default_stop_service
        fn(self.cfg.service_unit)

    def _find_codex_pids(self) -> list[int]:
        fn = self.cfg.find_codex_pids_fn or _default_find_codex_pids
        return list(fn())

    def _terminate_pids(self, pids: list[int]) -> None:
        fn = self.cfg.terminate_pids_fn or _default_terminate_pids
        fn(pids)

    def _fetch_usage(self, access_token: str, account_id: str) -> dict[str, Any]:
        fn = self.cfg.fetch_usage_fn or _default_fetch_usage
        return fn(access_token, account_id, self.cfg.quota_timeout_sec)

    def _get_app_version(self, refresh_apt: bool = False) -> dict[str, Any]:
        if self.cfg.app_version_fn is not None:
            return dict(self.cfg.app_version_fn(refresh_apt))
        return _default_app_version_info(refresh_apt, self.cfg.resolved_app_id, self.cfg.desktop_apps_lib)

    def _codex_running_state(self) -> dict[str, Any]:
        service_active = self._is_service_active()
        pids = self._find_codex_pids()
        return {
            "running": bool(service_active or pids),
            "service_active": service_active,
            "process_count": len(pids),
            "app_id": self.cfg.resolved_app_id,
        }

    def _ensure_codex_stopped(self, allow_stop: bool) -> bool:
        """Stop Codex cleanly before swapping files. Returns True if it was running."""
        running = self._codex_running_state()
        if not running["running"]:
            return False
        if not allow_stop:
            raise SwitchError("Codex 当前正在运行。请先保存工作并关闭 Codex，或允许自动停止后再操作。")

        if running["service_active"]:
            self._stop_service()

        deadline = time.monotonic() + max(1.0, self.cfg.stop_timeout_sec)
        term_sent = False
        while time.monotonic() < deadline:
            state = self._codex_running_state()
            if not state["running"]:
                time.sleep(0.15)
                return True
            if not state["service_active"] and state["process_count"] > 0 and not term_sent:
                pids = self._find_codex_pids()
                if pids:
                    self._terminate_pids(pids)
                    term_sent = True
            time.sleep(0.2)

        if self._codex_running_state()["running"]:
            raise SwitchError(
                "等待 Codex 退出超时，已中止操作以保护本地数据库与登录状态。请手动关闭 Codex 后重试。"
            )
        return True

    def _upgrade_state_in_place(self, state: dict[str, Any]) -> bool:
        changed = False
        if state.get("schema_version") != SCHEMA_VERSION:
            state["schema_version"] = SCHEMA_VERSION
            changed = True
        norm_settings = _normalize_settings(state.get("settings"))
        if state.get("settings") != norm_settings:
            state["settings"] = norm_settings
            changed = True
        if not isinstance(state.get("shared"), dict):
            state["shared"] = {"sanitized_rollouts": {}, "last_merge_at": "", "last_backup": ""}
            changed = True
        for item in state.get("profiles", {}).values():
            if "auto_pool" not in item:
                item["auto_pool"] = True
                changed = True
            if "switched_at_ts" not in item:
                item["switched_at_ts"] = 0
                changed = True
        return changed

    def _load_state_unlocked(self) -> dict[str, Any]:
        _ensure_private_dir(self.cfg.switcher_dir)  # type: ignore[arg-type]
        _ensure_private_dir(self.cfg.profiles_dir)
        if self.cfg.state_path.is_file():
            try:
                data = json.loads(self.cfg.state_path.read_text(encoding="utf-8"))
                if isinstance(data, dict) and isinstance(data.get("profiles"), dict):
                    profiles = data["profiles"]
                    active_id = data.get("active_id")
                    pending = data.get("pending_tx")
                    has_valid_pending = (
                        isinstance(pending, dict)
                        and pending.get("from") in profiles
                        and pending.get("to") in profiles
                    )
                    if profiles and active_id not in profiles and not has_valid_pending:
                        raise SwitchError(
                            f"状态文件 active_id ({active_id}) 无效，未指向任何已登记账号配置。"
                        )
                    if self._upgrade_state_in_place(data):
                        _atomic_write_json(self.cfg.state_path, data)
                    return data
            except (OSError, ValueError) as exc:
                raise SwitchError(f"状态文件损坏，无法读取：{exc}") from exc

        # First-time non-destructive initialization: register the existing live
        # Codex state in place without moving or modifying any running files.
        live = self.cfg.live_slot_paths()
        meta = inspect_codex_home(live["codex_home"])
        default_name = "默认主账号"
        if meta.get("email"):
            prefix = meta["email"].split("@", 1)[0].strip()
            if prefix:
                default_name = prefix[:PROFILE_NAME_MAX]

        profile_id = f"acct-{uuid.uuid4().hex[:8]}"
        now = utc_now_iso()
        _ensure_private_dir(self.cfg.profile_dir(profile_id))
        state: dict[str, Any] = {
            "schema_version": SCHEMA_VERSION,
            "active_id": profile_id,
            "pending_tx": None,
            "settings": _default_settings(),
            "shared": {"sanitized_rollouts": {}, "last_merge_at": "", "last_backup": ""},
            "profiles": {
                profile_id: {
                    "id": profile_id,
                    "name": default_name,
                    "note": "",
                    "auto_pool": True,
                    "switched_at_ts": 0,
                    "created_at": now,
                    "last_used_at": now,
                    "cached_meta": meta,
                    "cached_quota": inspect_local_quota(live["codex_home"]),
                }
            },
        }
        _atomic_write_json(self.cfg.state_path, state)
        return state

    def _recover_pending_tx_unlocked(self, state: dict[str, Any]) -> bool:
        """Complete an interrupted slice-swap transaction deterministically."""
        tx = state.get("pending_tx")
        if not isinstance(tx, dict):
            return False

        from_id = tx.get("from")
        to_id = tx.get("to")
        phase = tx.get("phase")
        profiles = state.get("profiles") or {}
        if from_id not in profiles or to_id not in profiles:
            state["pending_tx"] = None
            _atomic_write_json(self.cfg.state_path, state)
            return False

        if self._codex_running_state()["running"]:
            raise SwitchError("检测到上次切换未完成且 Codex 正在运行，请先关闭 Codex 后重试恢复。")

        data_mode = str(tx.get("data_mode") or state["settings"]["data_mode"])
        if data_mode not in VALID_DATA_MODES:
            data_mode = state["settings"]["data_mode"]

        live = self.cfg.live_slot_paths()
        from_slots = self.cfg.profile_slot_paths(from_id)
        to_slots = self.cfg.profile_slot_paths(to_id)

        if phase == "stowing":
            _ensure_private_dir(self.cfg.profile_dir(from_id))
            for slot in SLOTS:
                _move_private_entries(live[slot], from_slots[slot], slot, data_mode, is_activating=False)
            tx["phase"] = "activating"
            _atomic_write_json(self.cfg.state_path, state)
            phase = "activating"

        if phase == "activating":
            for slot in SLOTS:
                statics = _static_shared_entry_set(slot)
                _move_private_entries(
                    to_slots[slot],
                    live[slot],
                    slot,
                    data_mode,
                    static_names=statics,
                    is_activating=True,
                )
            _ensure_private_dir(live["keyring"])
            state["active_id"] = to_id
            state["pending_tx"] = None
            state["profiles"][to_id]["last_used_at"] = utc_now_iso()
            state["profiles"][to_id]["switched_at_ts"] = int(time.time())
            state["profiles"][to_id]["cached_meta"] = inspect_codex_home(live["codex_home"])
            _atomic_write_json(self.cfg.state_path, state)
            return True

        state["pending_tx"] = None
        _atomic_write_json(self.cfg.state_path, state)
        return False

    def _resolve_profile_id(self, state: dict[str, Any], selector: str) -> str:
        selector = str(selector or "").strip()
        if not selector:
            raise SwitchError("请指定目标账号名称或 ID。")
        profiles: dict[str, dict[str, Any]] = state["profiles"]
        if selector in profiles:
            return selector

        lower = selector.lower()
        exact_name = [pid for pid, item in profiles.items() if str(item.get("name", "")).lower() == lower]
        if len(exact_name) == 1:
            return exact_name[0]
        if len(exact_name) > 1:
            raise SwitchError(f"存在多个同名账号「{selector}」，请使用账号 ID 指定。")

        exact_email = [
            pid
            for pid, item in profiles.items()
            if str((item.get("cached_meta") or {}).get("email", "")).lower() == lower
        ]
        if len(exact_email) == 1:
            return exact_email[0]
        if len(exact_email) > 1:
            raise SwitchError(f"存在多个使用相同邮箱「{selector}」的账号配置，请使用账号名称或 ID 指定。")

        raise SwitchError(f"未找到账号「{selector}」。")

    def _pick_quota_snapshot(
        self,
        item: dict[str, Any],
        codex_home: Path,
        logged_in: bool,
        *,
        is_active: bool,
        data_mode: str,
    ) -> dict[str, Any] | None:
        if not logged_in:
            return None
        cached = item.get("cached_quota") if isinstance(item.get("cached_quota"), dict) else None
        if data_mode == "shared" and not is_active:
            # In shared mode inactive profiles cannot read shared sessions/.
            return cached
        min_mtime = int(item.get("switched_at_ts") or 0) if data_mode == "shared" else 0
        local = inspect_local_quota(codex_home, min_mtime=min_mtime)
        if cached and local:
            cached_ts = int(cached.get("fetched_ts") or 0)
            local_ts = int(local.get("fetched_ts") or 0)
            return local if local_ts > cached_ts else cached
        return cached or local

    def _private_slot_size_bytes(self, slots: dict[str, Path], data_mode: str, is_active: bool) -> int:
        if not is_active:
            return sum(dir_size_bytes(p) for p in slots.values())
        total = 0
        for slot, root in slots.items():
            if not root.is_dir():
                continue
            try:
                for entry in root.iterdir():
                    if _is_shared_entry(entry.name, slot, data_mode):
                        continue
                    total += dir_size_bytes(entry)
            except OSError:
                continue
        return total

    def _shared_size_bytes(self, data_mode: str) -> int:
        live = self.cfg.live_slot_paths()
        total = 0
        for slot in ("codex_home", "config_codex"):
            root = live[slot]
            if not root.is_dir():
                continue
            try:
                for entry in root.iterdir():
                    if _is_shared_entry(entry.name, slot, data_mode) and not entry.is_symlink():
                        total += dir_size_bytes(entry)
            except OSError:
                continue
        return total

    def _scan_storage_unlocked(self, state: dict[str, Any], data_mode: str) -> tuple[dict[str, int], int, dict[str, int]]:
        """Single-pass scan returning (profile_private_bytes, shared_bytes, reclaimable)."""
        active_id = state.get("active_id")
        live = self.cfg.live_slot_paths()
        profile_sizes: dict[str, int] = {}
        shared_bytes = 0
        dup_static = 0
        logs_bytes = 0
        browser_bytes = 0

        for pid in state["profiles"]:
            is_active = pid == active_id
            slots = live if is_active else self.cfg.profile_slot_paths(pid)
            priv_total = 0
            for slot in SLOTS:
                root = slots[slot]
                if not root.is_dir():
                    continue
                if slot == "state_codex":
                    sz = dir_size_bytes(root)
                    logs_bytes += sz
                    priv_total += sz
                    continue
                statics = _static_shared_entry_set(slot) if not is_active else frozenset()
                try:
                    entries = list(root.iterdir())
                except OSError:
                    continue
                for entry in entries:
                    name = entry.name
                    if slot == "config_codex" and name == "Default" and entry.is_dir() and not entry.is_symlink():
                        default_sz = dir_size_bytes(entry)
                        if is_active:
                            if _is_shared_entry(name, slot, data_mode):
                                shared_bytes += default_sz
                            else:
                                priv_total += default_sz
                        else:
                            priv_total += default_sz
                            if name in statics:
                                dup_static += default_sz
                        for sub in CONFIG_CODEX_PRUNABLE_DEFAULT_SUBS:
                            browser_bytes += dir_size_bytes(entry / sub)
                        continue
                    sz = dir_size_bytes(entry)
                    if is_active:
                        if _is_shared_entry(name, slot, data_mode):
                            if not entry.is_symlink():
                                shared_bytes += sz
                        else:
                            priv_total += sz
                    else:
                        priv_total += sz
                        if name in statics:
                            dup_static += sz
                    if slot == "codex_home" and _is_prunable_codex_entry(name):
                        logs_bytes += sz
                    elif slot == "config_codex" and name in CONFIG_CODEX_PRUNABLE_TOP:
                        browser_bytes += sz
            profile_sizes[pid] = priv_total

        codex_cache = self.cfg.home / ".cache" / "Codex"
        if codex_cache.is_dir():
            browser_bytes += dir_size_bytes(codex_cache)

        apt_bytes = _estimate_apt_archive_bytes()
        user_cache_bytes = 0
        for name in USER_CACHE_PRUNABLE_DIRS:
            user_cache_bytes += dir_size_bytes(self.cfg.home / ".cache" / name)

        safe_total = dup_static + logs_bytes + browser_bytes
        reclaim = {
            "duplicate_static_bytes": dup_static,
            "logs_bytes": logs_bytes,
            "browser_cache_bytes": browser_bytes,
            "apt_cache_bytes": apt_bytes,
            "user_cache_bytes": user_cache_bytes,
            "safe_bytes": safe_total,
            "total_bytes": safe_total + apt_bytes,
        }
        return profile_sizes, shared_bytes, reclaim

    def _estimate_reclaimable_bytes(self, state: dict[str, Any]) -> dict[str, int]:
        _, _, reclaim = self._scan_storage_unlocked(state, state["settings"]["data_mode"])
        return reclaim

    def _build_profile_views_unlocked(
        self,
        state: dict[str, Any],
        include_sizes: bool = True,
        precomputed_sizes: dict[str, int] | None = None,
    ) -> list[dict[str, Any]]:
        active_id = state.get("active_id")
        data_mode = state["settings"]["data_mode"]
        live = self.cfg.live_slot_paths()
        profiles_map: dict[str, dict[str, Any]] = state["profiles"]

        changed = False
        views: list[dict[str, Any]] = []
        identity_counts: dict[str, int] = {}

        shared_sessions = _count_session_index(live["codex_home"]) if data_mode == "shared" else 0

        for pid, item in profiles_map.items():
            is_active = pid == active_id
            slots = live if is_active else self.cfg.profile_slot_paths(pid)
            meta = inspect_codex_home(slots["codex_home"])
            if data_mode == "shared" and not is_active:
                meta["session_count"] = shared_sessions
            if meta != item.get("cached_meta"):
                old_acct = (item.get("cached_meta") or {}).get("account_id")
                if old_acct and old_acct != meta.get("account_id"):
                    item["cached_quota"] = None
                item["cached_meta"] = meta
                changed = True

            quota = self._pick_quota_snapshot(
                item,
                slots["codex_home"],
                bool(meta.get("logged_in")),
                is_active=is_active,
                data_mode=data_mode,
            )
            if quota is not None and quota != item.get("cached_quota"):
                item["cached_quota"] = quota
                changed = True

            ident_key = (meta.get("account_id") or meta.get("email") or "").lower()
            if ident_key:
                identity_counts[ident_key] = identity_counts.get(ident_key, 0) + 1

            if include_sizes:
                if precomputed_sizes is not None and pid in precomputed_sizes:
                    size_bytes = precomputed_sizes[pid]
                else:
                    size_bytes = self._private_slot_size_bytes(slots, data_mode, is_active)
            else:
                size_bytes = 0

            views.append(
                {
                    "id": pid,
                    "name": item.get("name", pid),
                    "note": item.get("note", ""),
                    "active": is_active,
                    "auto_pool": bool(item.get("auto_pool", True)),
                    "logged_in": bool(meta.get("logged_in")),
                    "auth_mode": meta.get("auth_mode", ""),
                    "email": meta.get("email", ""),
                    "display_name": meta.get("display_name", ""),
                    "plan": meta.get("plan", "") or (quota.get("plan_type", "") if isinstance(quota, dict) else ""),
                    "account_id_masked": meta.get("account_id_masked", ""),
                    "subscription_until": meta.get("subscription_until", ""),
                    "last_refresh": meta.get("last_refresh", ""),
                    "session_count": int(meta.get("session_count", 0)),
                    "size_bytes": size_bytes,
                    "created_at": item.get("created_at", ""),
                    "last_used_at": item.get("last_used_at", ""),
                    "codex_home_path": str(slots["codex_home"]),
                    "quota": quota,
                    "_ident_key": ident_key,
                }
            )

        for view in views:
            ident_key = view.pop("_ident_key", "")
            view["duplicate_identity"] = bool(ident_key and identity_counts.get(ident_key, 0) > 1)

        if changed:
            _atomic_write_json(self.cfg.state_path, state)

        views.sort(key=lambda v: (not v["active"], v["created_at"], v["name"].lower()))
        return views

    def _same_account_profile_ids(self, state: dict[str, Any]) -> set[str]:
        active_id = state.get("active_id")
        if not active_id or active_id not in state["profiles"]:
            return set()
        active_acct = str((state["profiles"][active_id].get("cached_meta") or {}).get("account_id") or "").strip().lower()
        if not active_acct:
            return set()
        excluded: set[str] = set()
        for pid, item in state["profiles"].items():
            if pid == active_id:
                continue
            acct = str((item.get("cached_meta") or {}).get("account_id") or "").strip().lower()
            if acct and acct == active_acct:
                excluded.add(pid)
        return excluded

    def _disk_stats(self) -> dict[str, int]:
        try:
            usage = shutil.disk_usage(self.cfg.home)
            return {
                "total_bytes": int(usage.total),
                "used_bytes": int(usage.used),
                "free_bytes": int(usage.free),
            }
        except OSError:
            return {"total_bytes": 0, "used_bytes": 0, "free_bytes": 0}

    def _build_status_payload_unlocked(
        self,
        state: dict[str, Any],
        *,
        include_sizes: bool = True,
        recovered: bool = False,
        refresh_apt: bool = False,
    ) -> dict[str, Any]:
        settings = state["settings"]
        auto_cfg = settings["auto_switch"]
        data_mode = settings["data_mode"]
        if include_sizes:
            profile_sizes, shared_size_bytes, reclaim = self._scan_storage_unlocked(state, data_mode)
        else:
            profile_sizes = None
            shared_size_bytes = 0
            reclaim = {
                "duplicate_static_bytes": 0,
                "logs_bytes": 0,
                "browser_cache_bytes": 0,
                "apt_cache_bytes": 0,
                "user_cache_bytes": 0,
                "safe_bytes": 0,
                "total_bytes": 0,
            }
        views = self._build_profile_views_unlocked(
            state,
            include_sizes=include_sizes,
            precomputed_sizes=profile_sizes,
        )
        active = next((v for v in views if v["active"]), None)
        same_acct_ids = self._same_account_profile_ids(state)
        return {
            "ok": True,
            "schema_version": SCHEMA_VERSION,
            "recovered": recovered,
            "active_id": state.get("active_id"),
            "active_profile": active,
            "recommended_id": pick_recommended_profile_id(
                views, policy=auto_cfg["policy"], exclude_ids=same_acct_ids
            ),
            "profiles": views,
            "codex": self._codex_running_state(),
            "disk": self._disk_stats(),
            "shared_size_bytes": shared_size_bytes,
            "reclaimable_bytes": reclaim["total_bytes"],
            "reclaimable": reclaim,
            "settings": copy.deepcopy(settings),
            "app_version": self._get_app_version(refresh_apt=refresh_apt),
            "switcher_dir": str(self.cfg.switcher_dir),
        }

    def get_status(self, include_sizes: bool = True) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            recovered = self._recover_pending_tx_unlocked(state)
            return self._build_status_payload_unlocked(
                state, include_sizes=include_sizes, recovered=recovered
            )

    def get_app_version(self, refresh_apt: bool = False, with_status: bool = False) -> dict[str, Any]:
        if with_status:
            with _FileLock(self.cfg.lock_path):
                state = self._load_state_unlocked()
                recovered = self._recover_pending_tx_unlocked(state)
                return self._build_status_payload_unlocked(
                    state, include_sizes=True, recovered=recovered, refresh_apt=refresh_apt
                )
        return {"ok": True, **self._get_app_version(refresh_apt=refresh_apt)}

    def update_settings(
        self,
        *,
        data_mode: str | None = None,
        auto_prune_on_switch: bool | None = None,
        auto_update_on_switch: bool | None = None,
        auto_switch_enabled: bool | None = None,
        threshold_5h: int | None = None,
        threshold_7d: int | None = None,
        interval_sec: int | None = None,
        policy: str | None = None,
        notify_only: bool | None = None,
    ) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            settings = state["settings"]
            if data_mode is not None:
                m = str(data_mode).strip().lower()
                if m not in VALID_DATA_MODES:
                    raise SwitchError(f"不支持的数据模式：{data_mode}（可选 shared / light / isolated）")
                settings["data_mode"] = m
            if auto_prune_on_switch is not None:
                settings["auto_prune_on_switch"] = bool(auto_prune_on_switch)
            if auto_update_on_switch is not None:
                settings["auto_update_on_switch"] = bool(auto_update_on_switch)

            auto = settings["auto_switch"]
            if auto_switch_enabled is not None:
                auto["enabled"] = bool(auto_switch_enabled)
            if notify_only is not None:
                auto["notify_only"] = bool(notify_only)
            if threshold_5h is not None:
                auto["threshold_5h"] = max(1, min(100, int(threshold_5h)))
            if threshold_7d is not None:
                auto["threshold_7d"] = max(1, min(100, int(threshold_7d)))
            if interval_sec is not None:
                auto["interval_sec"] = max(15, min(3600, int(interval_sec)))
            if policy is not None:
                p = str(policy).strip().lower()
                if p not in VALID_POLICIES:
                    raise SwitchError(f"不支持的选号策略：{policy}")
                auto["policy"] = p

            state["settings"] = _normalize_settings(settings)
            _atomic_write_json(self.cfg.state_path, state)
            return self._build_status_payload_unlocked(state, include_sizes=True)

    def set_profile_pool(self, selector: str, enabled: bool) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            target_id = self._resolve_profile_id(state, selector)
            state["profiles"][target_id]["auto_pool"] = bool(enabled)
            _atomic_write_json(self.cfg.state_path, state)
            return self._build_status_payload_unlocked(state, include_sizes=True)

    def _extract_profile_credentials(self, state: dict[str, Any], pid: str) -> tuple[str, str]:
        active_id = state.get("active_id")
        live = self.cfg.live_slot_paths()
        codex_home = live["codex_home"] if pid == active_id else self.cfg.profile_slot_paths(pid)["codex_home"]
        auth = _read_auth_dict(codex_home)
        tokens = auth.get("tokens") if isinstance(auth, dict) else None
        if not isinstance(tokens, dict):
            return "", ""
        access_token = str(tokens.get("access_token") or "").strip()
        account_id = str(tokens.get("account_id") or "").strip()
        if not account_id:
            claims = _decode_jwt_payload(str(tokens.get("id_token") or ""))
            auth_claims = claims.get("https://api.openai.com/auth")
            if isinstance(auth_claims, dict):
                account_id = str(auth_claims.get("chatgpt_account_id") or "").strip()
        return access_token, account_id

    def _fetch_quota_for_creds(self, access_token: str, account_id: str) -> dict[str, Any]:
        if not access_token:
            return {"ok": False, "reason": "未登录或非 ChatGPT 订阅账号", "http_status": 0}
        try:
            raw = self._fetch_usage(access_token, account_id)
            normalized = normalize_wham_usage(raw)
            return {"ok": True, "quota": normalized}
        except urllib.error.HTTPError as exc:
            if exc.code in (401, 403):
                msg = "登录令牌已失效，请切到该账号并打开 Codex 重新登录"
            elif exc.code == 429:
                msg = "额度查询过于频繁，请稍后再试"
            else:
                msg = f"接口返回状态码 {exc.code}"
            return {"ok": False, "reason": msg, "http_status": int(exc.code)}
        except Exception as exc:
            return {"ok": False, "reason": f"额度查询失败：{exc}", "http_status": 0}

    def _apply_quota_fetch_result(self, item: dict[str, Any], outcome: dict[str, Any]) -> None:
        if outcome.get("ok"):
            item["cached_quota"] = outcome["quota"]
            return
        reason = str(outcome.get("reason") or "")
        if reason == "未登录或非 ChatGPT 订阅账号":
            return
        prev = item.get("cached_quota") if isinstance(item.get("cached_quota"), dict) else None
        http_status = int(outcome.get("http_status") or 0)
        if prev:
            updated = {**prev, "error": reason}
        else:
            updated = {
                "error": reason,
                "fetched_at": utc_now_iso(),
                "fetched_ts": int(time.time()),
            }
        if http_status:
            updated["http_status"] = http_status
        item["cached_quota"] = updated

    def refresh_quota(self, selector: str | None = None) -> dict[str, Any]:
        """Query live 5h/7d rate-limit windows concurrently without holding the file lock."""
        creds: list[tuple[str, str, str]] = []
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            if selector:
                target_ids = [self._resolve_profile_id(state, selector)]
            else:
                target_ids = list(state["profiles"].keys())
            for pid in target_ids:
                access_token, account_id = self._extract_profile_credentials(state, pid)
                creds.append((pid, access_token, account_id))

        results: dict[str, dict[str, Any]] = {}
        fetchable = [(pid, tok, acct) for pid, tok, acct in creds if tok]
        for pid, tok, _ in creds:
            if not tok:
                results[pid] = {"ok": False, "reason": "未登录或非 ChatGPT 订阅账号"}

        if fetchable:
            workers = min(4, len(fetchable))
            if workers == 1:
                pid, tok, acct = fetchable[0]
                results[pid] = self._fetch_quota_for_creds(tok, acct)
            else:
                with ThreadPoolExecutor(max_workers=workers) as pool:
                    future_map = {
                        pool.submit(self._fetch_quota_for_creds, tok, acct): pid
                        for pid, tok, acct in fetchable
                    }
                    for fut, pid in future_map.items():
                        try:
                            results[pid] = fut.result()
                        except Exception as exc:
                            results[pid] = {"ok": False, "reason": f"额度查询失败：{exc}", "http_status": 0}

        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            for pid, _, orig_acct in creds:
                item = state["profiles"].get(pid)
                if item is None:
                    continue
                cur_acct = str((item.get("cached_meta") or {}).get("account_id") or "").strip()
                if orig_acct and cur_acct and cur_acct != orig_acct:
                    continue
                if pid in results:
                    self._apply_quota_fetch_result(item, results[pid])
            _atomic_write_json(self.cfg.state_path, state)
            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            clean_results = {
                pid: {k: v for k, v in res.items() if k != "http_status"}
                for pid, res in results.items()
            }
            payload["results"] = clean_results
            return payload

    def check_auto_switch(self, refresh_live: bool = False) -> dict[str, Any]:
        """Evaluate whether the active profile reached threshold and pick a target."""
        fetch_creds: tuple[str, str, str] | None = None
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            auto = state["settings"]["auto_switch"]
            if not bool(auto.get("enabled")):
                return {
                    "ok": True,
                    "enabled": False,
                    "notify_only": bool(auto.get("notify_only")),
                    "threshold_5h": int(auto["threshold_5h"]),
                    "threshold_7d": int(auto["threshold_7d"]),
                    "interval_sec": int(auto.get("interval_sec", 60)),
                    "policy": str(auto["policy"]),
                    "should_switch": False,
                    "deferred": False,
                    "target_id": None,
                    "target_name": "",
                    "reason": "自动切号未开启",
                    "active_id": state.get("active_id"),
                    "active_usage_5h": 0.0,
                    "active_usage_7d": 0.0,
                }
            self._recover_pending_tx_unlocked(state)
            active_id = state.get("active_id")
            if refresh_live and active_id in state["profiles"]:
                tok, acct = self._extract_profile_credentials(state, active_id)
                if tok:
                    fetch_creds = (active_id, tok, acct)

        fetched_outcome: dict[str, Any] | None = None
        if fetch_creds is not None:
            fetched_outcome = self._fetch_quota_for_creds(fetch_creds[1], fetch_creds[2])

        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            auto = state["settings"]["auto_switch"]
            active_id = state.get("active_id")
            th5 = float(auto["threshold_5h"])
            th7 = float(auto["threshold_7d"])
            policy = str(auto["policy"])

            if fetch_creds is not None and fetched_outcome is not None and active_id == fetch_creds[0]:
                item = state["profiles"].get(active_id)
                if item is not None:
                    self._apply_quota_fetch_result(item, fetched_outcome)
                    _atomic_write_json(self.cfg.state_path, state)

            base: dict[str, Any] = {
                "ok": True,
                "enabled": bool(auto["enabled"]),
                "notify_only": bool(auto["notify_only"]),
                "threshold_5h": int(th5),
                "threshold_7d": int(th7),
                "interval_sec": int(auto.get("interval_sec", 60)),
                "policy": policy,
                "should_switch": False,
                "deferred": False,
                "target_id": None,
                "target_name": "",
                "reason": "",
                "active_id": active_id,
                "active_usage_5h": 0.0,
                "active_usage_7d": 0.0,
            }
            if not base["enabled"]:
                base["reason"] = "自动切号未开启"
                return base

            views = self._build_profile_views_unlocked(state, include_sizes=False)
            active = next((v for v in views if v["id"] == active_id), None)
            if not active or not active.get("logged_in"):
                base["reason"] = "当前账号未登录"
                return base

            now_ts = int(time.time())
            quota = active.get("quota")
            p5 = effective_window_usage(quota.get("primary"), now_ts) if isinstance(quota, dict) else 0.0
            p7 = effective_window_usage(quota.get("secondary"), now_ts) if isinstance(quota, dict) else 0.0
            limit_hit = _is_quota_limit_hit(quota, now_ts)
            base["active_usage_5h"] = p5
            base["active_usage_7d"] = p7

            triggered_reason = ""
            if limit_hit:
                triggered_reason = "当前账号已达用量上限"
            elif p5 >= th5:
                triggered_reason = f"5h 用量已达 {p5:.0f}% (阈值 {th5:.0f}%)"
            elif p7 >= th7:
                triggered_reason = f"7d 用量已达 {p7:.0f}% (阈值 {th7:.0f}%)"

            if not triggered_reason:
                base["reason"] = "额度充足"
                return base

            same_acct_ids = self._same_account_profile_ids(state)
            target_id = pick_recommended_profile_id(
                views,
                now_ts=now_ts,
                policy=policy,
                require_auto_pool=True,
                threshold_5h=th5,
                threshold_7d=th7,
                exclude_ids=same_acct_ids,
            )
            if not target_id:
                base["reason"] = f"{triggered_reason}，但无可用备用号"
                return base

            target = next((v for v in views if v["id"] == target_id), None)
            base["target_id"] = target_id
            base["target_name"] = target["name"] if target else target_id

            live_codex = self.cfg.live_slot_paths()["codex_home"]
            if self._codex_running_state()["running"] and is_codex_actively_generating(
                live_codex, self.cfg.active_gen_window_sec
            ):
                base["deferred"] = True
                base["reason"] = f"{triggered_reason}，对话生成中已顺延"
                return base

            base["should_switch"] = True
            base["reason"] = triggered_reason
            return base

    def create_profile(
        self,
        name: str,
        note: str = "",
        copy_prefs: bool = True,
        copy_skills: bool = True,
        switch_now: bool = False,
        stop_if_running: bool = True,
    ) -> dict[str, Any]:
        clean_name = _sanitize_name(name)
        clean_note = _sanitize_note(note)

        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            data_mode = state["settings"]["data_mode"]

            for item in state["profiles"].values():
                if str(item.get("name", "")).lower() == clean_name.lower():
                    raise SwitchError(f"已存在名为「{clean_name}」的账号配置，请换一个名称。")

            profile_id = f"acct-{uuid.uuid4().hex[:8]}"
            pdir = self.cfg.profile_dir(profile_id)
            _ensure_private_dir(pdir)
            slots = self.cfg.profile_slot_paths(profile_id)
            for s in SLOTS:
                _ensure_private_dir(slots[s])

            live_codex_home = self.cfg.live_slot_paths()["codex_home"]
            seeded_prefs = False
            if copy_prefs:
                safe_toml = extract_safe_config_toml(live_codex_home / "config.toml")
                if safe_toml:
                    target_cfg = slots["codex_home"] / "config.toml"
                    target_cfg.write_text(safe_toml, encoding="utf-8")
                    if os.name == "posix":
                        try:
                            os.chmod(target_cfg, 0o600)
                        except OSError:
                            pass
                    seeded_prefs = True

            copied_items: list[str] = []
            if copy_skills and data_mode == "isolated":
                copied_items = copy_personal_instructions(live_codex_home, slots["codex_home"])

            now = utc_now_iso()
            state["profiles"][profile_id] = {
                "id": profile_id,
                "name": clean_name,
                "note": clean_note,
                "auto_pool": True,
                "switched_at_ts": 0,
                "created_at": now,
                "last_used_at": "",
                "cached_meta": inspect_codex_home(slots["codex_home"]),
                "cached_quota": None,
            }
            _atomic_write_json(self.cfg.state_path, state)

            switched = False
            stopped_app = False
            if switch_now:
                stopped_app = self._swap_unlocked(state, profile_id, stop_if_running=stop_if_running)
                switched = True

            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            created = next((v for v in payload["profiles"] if v["id"] == profile_id), None)
            payload.update(
                {
                    "created": created,
                    "seeded_prefs": seeded_prefs,
                    "copied_items": copied_items,
                    "switched": switched,
                    "stopped_app": stopped_app,
                }
            )
            return payload

    def _swap_unlocked(self, state: dict[str, Any], target_id: str, stop_if_running: bool) -> bool:
        current_id = state.get("active_id")
        if current_id == target_id:
            return False

        stopped_app = self._ensure_codex_stopped(allow_stop=stop_if_running)
        data_mode = state["settings"]["data_mode"]
        auto_prune = bool(state["settings"].get("auto_prune_on_switch", True))

        live = self.cfg.live_slot_paths()
        from_slots = self.cfg.profile_slot_paths(current_id)
        to_slots = self.cfg.profile_slot_paths(target_id)
        _ensure_private_dir(self.cfg.profile_dir(current_id))
        _ensure_private_dir(self.cfg.profile_dir(target_id))

        # Verify no conflicting private entries exist before touching anything.
        for slot in SLOTS:
            _check_private_conflicts(live[slot], from_slots[slot], slot, data_mode)

        # Save outgoing account's local quota snapshot before sessions/ stays shared.
        cur_item = state["profiles"][current_id]
        cur_meta = inspect_codex_home(live["codex_home"])
        if cur_meta.get("logged_in"):
            min_mtime = int(cur_item.get("switched_at_ts") or 0) if data_mode == "shared" else 0
            local_q = inspect_local_quota(live["codex_home"], min_mtime=min_mtime)
            prev_q = cur_item.get("cached_quota") if isinstance(cur_item.get("cached_quota"), dict) else None
            if local_q and (not prev_q or int(local_q.get("fetched_ts") or 0) >= int(prev_q.get("fetched_ts") or 0)):
                cur_item["cached_quota"] = local_q

        # Sanitize shared DBs and rollout JSONLs to prevent cross-account linkage.
        if data_mode == "shared":
            sanitize_shared_codex_data(live["codex_home"], state)

        # Optional transient log/cache prune on outgoing live slots.
        if auto_prune:
            _prune_profile_transient(live["codex_home"], live["config_codex"], live["state_codex"])

        # Remember source config path so we can merge trusted [projects.*] into target.
        src_cfg_snapshot = ""
        if data_mode in ("shared", "light"):
            src_cfg_snapshot = extract_safe_config_toml(live["codex_home"] / "config.toml")

        # Phase 1: record transaction and stow outgoing private slice.
        state["pending_tx"] = {
            "from": current_id,
            "to": target_id,
            "phase": "stowing",
            "data_mode": data_mode,
            "started_at": utc_now_iso(),
        }
        _atomic_write_json(self.cfg.state_path, state)

        for slot in SLOTS:
            _move_private_entries(live[slot], from_slots[slot], slot, data_mode, is_activating=False)

        # Phase 2: activate incoming private slice.
        state["pending_tx"]["phase"] = "activating"
        _atomic_write_json(self.cfg.state_path, state)

        for slot in SLOTS:
            statics = _static_shared_entry_set(slot)
            _move_private_entries(
                to_slots[slot],
                live[slot],
                slot,
                data_mode,
                static_names=statics,
                is_activating=True,
            )
            if slot == "keyring":
                _ensure_private_dir(live[slot])

        # Propagate trusted project paths without overwriting target settings.
        if data_mode in ("shared", "light") and src_cfg_snapshot:
            try:
                tmp_src = self.cfg.switcher_dir / ".tmp_src_cfg.toml"  # type: ignore[operator]
                tmp_src.write_text(src_cfg_snapshot, encoding="utf-8")
                try:
                    merge_trusted_projects_toml([tmp_src], live["codex_home"] / "config.toml")
                finally:
                    _remove_path(tmp_src)
            except OSError:
                pass

        # Commit transaction.
        state["active_id"] = target_id
        state["pending_tx"] = None
        state["profiles"][target_id]["last_used_at"] = utc_now_iso()
        state["profiles"][target_id]["switched_at_ts"] = int(time.time())
        state["profiles"][target_id]["cached_meta"] = inspect_codex_home(live["codex_home"])
        state["profiles"][current_id]["cached_meta"] = inspect_codex_home(from_slots["codex_home"])
        _atomic_write_json(self.cfg.state_path, state)
        return stopped_app

    def switch_profile(
        self,
        selector: str,
        stop_if_running: bool = True,
        expect_active: str | None = None,
    ) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            previous_id = state.get("active_id")
            if expect_active and previous_id != expect_active:
                return {
                    "ok": True,
                    "skipped": True,
                    "reason": "active_changed",
                    "active_id": previous_id,
                    "expected_active_id": expect_active,
                }
            target_id = self._resolve_profile_id(state, selector)

            if target_id == previous_id:
                payload = self._build_status_payload_unlocked(state, include_sizes=True)
                payload.update(
                    {
                        "changed": False,
                        "stopped_app": False,
                        "previous_id": previous_id,
                    }
                )
                return payload

            stopped_app = self._swap_unlocked(state, target_id, stop_if_running=stop_if_running)
            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload.update(
                {
                    "changed": True,
                    "stopped_app": stopped_app,
                    "previous_id": previous_id,
                }
            )
            return payload

    def switch_to_best(self, stop_if_running: bool = True) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            views = self._build_profile_views_unlocked(state, include_sizes=False)
            policy = state["settings"]["auto_switch"]["policy"]
            same_acct_ids = self._same_account_profile_ids(state)
            rec = pick_recommended_profile_id(views, policy=policy, exclude_ids=same_acct_ids)
            if not rec:
                raise SwitchError("没有可切换的备用已登录账号，或备用账号额度已耗尽。")
            previous_id = state.get("active_id")
            stopped_app = self._swap_unlocked(state, rec, stop_if_running=stop_if_running)
            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload.update(
                {
                    "changed": True,
                    "stopped_app": stopped_app,
                    "previous_id": previous_id,
                }
            )
            return payload

    def merge_profiles_to_shared(self, stop_if_running: bool = True) -> dict[str, Any]:
        """Losslessly consolidate all inactive profiles' history/projects/memories into live shared store."""
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            stopped_app = self._ensure_codex_stopped(allow_stop=stop_if_running)

            active_id = state.get("active_id")
            live = self.cfg.live_slot_paths()
            live_ch = live["codex_home"]
            _ensure_private_dir(live_ch)

            # 1. Tiny metadata backup before any mutation
            backup_sources: list[tuple[str, Path]] = [(f"active_{active_id}", live_ch)]
            inactive_ids = [pid for pid in state["profiles"] if pid != active_id]
            for pid in inactive_ids:
                backup_sources.append((pid, self.cfg.profile_slot_paths(pid)["codex_home"]))
            backup_path = _create_meta_backup(self.cfg.backups_dir, backup_sources)

            # Preserve active account local quota snapshot before merging foreign sessions
            act_item = state["profiles"][active_id]
            if inspect_codex_home(live_ch).get("logged_in"):
                lq = inspect_local_quota(live_ch)
                prev_q = act_item.get("cached_quota") if isinstance(act_item.get("cached_quota"), dict) else None
                if lq and (not prev_q or int(lq.get("fetched_ts") or 0) >= int(prev_q.get("fetched_ts") or 0)):
                    act_item["cached_quota"] = lq

            stats: dict[str, Any] = {
                "profiles_merged": 0,
                "threads_added": 0,
                "projects_deduped": 0,
                "files_moved": 0,
                "freed_bytes": 0,
                "warnings": [],
                "backup_path": str(backup_path) if backup_path else "",
            }
            warnings: list[str] = stats["warnings"]

            all_cfgs: list[Path] = [live_ch / "config.toml"]
            for pid in inactive_ids:
                src_ch = self.cfg.profile_slot_paths(pid)["codex_home"]
                if not src_ch.is_dir():
                    continue
                stats["profiles_merged"] += 1
                all_cfgs.append(src_ch / "config.toml")

                # Preserve inactive profile local quota snapshot before moving sessions
                item = state["profiles"][pid]
                if inspect_codex_home(src_ch).get("logged_in"):
                    lq = inspect_local_quota(src_ch)
                    prev_q = item.get("cached_quota") if isinstance(item.get("cached_quota"), dict) else None
                    if lq and (not prev_q or int(lq.get("fetched_ts") or 0) >= int(prev_q.get("fetched_ts") or 0)):
                        item["cached_quota"] = lq

                # Move heavy media/session directories (O(1) rename, zero extra space)
                for dirname in ("sessions", "attachments", "generated_images", "visualizations", "skills", "memories", "memories_v2"):
                    stats["files_moved"] += _merge_tree_move(src_ch / dirname, live_ch / dirname, keep_larger=True)

                src_agents = src_ch / "AGENTS.md"
                dst_agents = live_ch / "AGENTS.md"
                if src_agents.is_file() and not src_agents.is_symlink():
                    if not dst_agents.exists():
                        _rename_path(src_agents, dst_agents)
                        stats["files_moved"] += 1
                    else:
                        stats["freed_bytes"] += _remove_path(src_agents)

                # Merge session_index.jsonl
                _merge_session_index(src_ch / "session_index.jsonl", live_ch / "session_index.jsonl")

                merged_db_names: set[str] = set()
                failed_db_names: set[str] = set()
                proj_map: dict[str, str] = {}

                # Merge versioned state_*.sqlite with project-root deduplication
                for src_db in _find_matching_files(src_ch, CODEX_STATE_DB_RE):
                    try:
                        pm, t_added, p_dedup = _merge_state_db(src_db, live_ch / src_db.name)
                        proj_map.update(pm)
                        stats["threads_added"] += t_added
                        stats["projects_deduped"] += p_dedup
                        merged_db_names.add(src_db.name)
                    except sqlite3.Error as exc:
                        failed_db_names.add(src_db.name)
                        warnings.append(f"{pid}/{src_db.name} 合并跳过：{exc}")

                # Merge versioned thread_history_*.sqlite, turn_metadata_*.sqlite, memories*.sqlite
                for src_db in _find_matching_files(src_ch, CODEX_THREAD_HISTORY_DB_RE):
                    try:
                        _merge_generic_sqlite(
                            src_db,
                            live_ch / src_db.name,
                            ("thread_history_projection_state", "thread_turns", "thread_items", "thread_realtime_items"),
                        )
                        merged_db_names.add(src_db.name)
                    except sqlite3.Error as exc:
                        failed_db_names.add(src_db.name)
                        warnings.append(f"{pid}/{src_db.name} 合并跳过：{exc}")

                for src_db in _find_matching_files(src_ch, CODEX_TURN_METADATA_DB_RE):
                    try:
                        _merge_turn_metadata_db(src_db, live_ch / src_db.name)
                        merged_db_names.add(src_db.name)
                    except sqlite3.Error as exc:
                        failed_db_names.add(src_db.name)
                        warnings.append(f"{pid}/{src_db.name} 合并跳过：{exc}")

                src_catalog = src_ch / "sqlite" / "codex.db"
                catalog_ok = False
                if src_catalog.is_file():
                    try:
                        _merge_codex_catalog_db(src_catalog, live_ch / "sqlite" / "codex.db", proj_map)
                        catalog_ok = True
                    except sqlite3.Error as exc:
                        warnings.append(f"{pid}/sqlite/codex.db 合并跳过：{exc}")

                for src_db in _find_matching_files(src_ch, CODEX_MEMORIES_DB_RE):
                    try:
                        _merge_generic_sqlite(src_db, live_ch / src_db.name, ("stage1_outputs",))
                        merged_db_names.add(src_db.name)
                    except sqlite3.Error as exc:
                        failed_db_names.add(src_db.name)
                        warnings.append(f"{pid}/{src_db.name} 合并跳过：{exc}")

                # Remove only successfully merged DB files and non-DB shared entries.
                for db_name in sorted(merged_db_names):
                    for suffix in ("", "-wal", "-shm"):
                        stats["freed_bytes"] += _remove_path(src_ch / (db_name + suffix))

                if catalog_ok:
                    for suffix in ("", "-wal", "-shm"):
                        stats["freed_bytes"] += _remove_path(src_ch / "sqlite" / ("codex.db" + suffix))
                    sqlite_dir = src_ch / "sqlite"
                    try:
                        if sqlite_dir.is_dir() and not any(sqlite_dir.iterdir()):
                            sqlite_dir.rmdir()
                    except OSError:
                        pass

                for entry in list(src_ch.iterdir()):
                    name = entry.name
                    if name == "sqlite" or not _is_migratable_shared_entry(name):
                        continue
                    is_sqlite_like = (
                        CODEX_STATE_DB_RE.match(name)
                        or CODEX_THREAD_HISTORY_DB_RE.match(name)
                        or CODEX_TURN_METADATA_DB_RE.match(name)
                        or CODEX_MEMORIES_DB_RE.match(name)
                        or name.endswith((".sqlite-wal", ".sqlite-shm"))
                    )
                    if is_sqlite_like:
                        base_db = re.sub(r"-(?:wal|shm)$", "", name)
                        if base_db in failed_db_names or base_db not in merged_db_names:
                            continue
                    stats["freed_bytes"] += _remove_path(entry)

            # Merge trusted [projects.*] into live and every inactive config.toml
            merge_trusted_projects_toml(all_cfgs, live_ch / "config.toml")
            for pid in inactive_ids:
                cfg_p = self.cfg.profile_slot_paths(pid)["codex_home"] / "config.toml"
                if cfg_p.is_file():
                    merge_trusted_projects_toml(all_cfgs, cfg_p)

            # Full anti-risk sanitization + DB compaction
            sanitize_stats = sanitize_shared_codex_data(live_ch, state)
            checkpoint_targets: list[Path] = []
            for pattern in (CODEX_STATE_DB_RE, CODEX_THREAD_HISTORY_DB_RE, CODEX_TURN_METADATA_DB_RE, CODEX_MEMORIES_DB_RE):
                checkpoint_targets.extend(_find_matching_files(live_ch, pattern))
            checkpoint_targets.append(live_ch / "sqlite" / "codex.db")
            seen_cp: set[Path] = set()
            for db_path in checkpoint_targets:
                if db_path not in seen_cp:
                    seen_cp.add(db_path)
                    _wal_checkpoint(db_path, vacuum=True)

            # Mark shared mode and record metadata
            state["settings"]["data_mode"] = "shared"
            shared_meta = state.setdefault("shared", {})
            shared_meta["last_merge_at"] = utc_now_iso()
            shared_meta["last_backup"] = str(backup_path) if backup_path else ""
            state["profiles"][active_id]["switched_at_ts"] = max(
                int(state["profiles"][active_id].get("switched_at_ts") or 0),
                0,
            )
            _atomic_write_json(self.cfg.state_path, state)

            # Count canonical totals
            total_threads = 0
            total_projects = 0
            state_dbs = _find_matching_files(live_ch, CODEX_STATE_DB_RE)
            s5 = (live_ch / "state_5.sqlite") if (live_ch / "state_5.sqlite").is_file() else (state_dbs[-1] if state_dbs else None)
            if s5 is not None and s5.is_file():
                try:
                    c = sqlite3.connect(_sqlite_ro_uri(s5), uri=True)
                    try:
                        if _table_exists(c, "threads"):
                            total_threads = int(c.execute("SELECT COUNT(*) FROM threads").fetchone()[0])
                        if _table_exists(c, "projects"):
                            total_projects = int(c.execute("SELECT COUNT(*) FROM projects").fetchone()[0])
                    finally:
                        c.close()
                except sqlite3.Error:
                    pass

            stats["total_threads"] = total_threads
            stats["total_projects"] = total_projects
            stats["sanitize"] = sanitize_stats
            stats["stopped_app"] = stopped_app

            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload["merge"] = stats
            return payload

    def sanitize_shared(self) -> dict[str, Any]:
        """Re-sanitize shared Codex sessions and SQLite caches under the current sanitizer version."""
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            summary = sanitize_shared_codex_data(self.cfg.live_slot_paths()["codex_home"], state)
            _atomic_write_json(self.cfg.state_path, state)
            return {"ok": True, "sanitized": summary}

    def prune_disk(
        self,
        *,
        include_apt: bool = False,
        include_user_caches: bool = False,
        stop_if_running: bool = False,
    ) -> dict[str, Any]:
        """Reclaim duplicate static assets, debug logs, browser caches, and optional apt/user caches."""
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)

            codex_running = self._codex_running_state()["running"]
            stopped_app = False
            if codex_running and stop_if_running:
                stopped_app = self._ensure_codex_stopped(allow_stop=True)
                codex_running = False

            active_id = state.get("active_id")
            live = self.cfg.live_slot_paths()
            breakdown = {
                "duplicate_static_bytes": 0,
                "logs_bytes": 0,
                "browser_cache_bytes": 0,
                "backups_bytes": 0,
                "apt_cache_bytes": 0,
                "user_cache_bytes": 0,
            }

            # 1. Inactive profiles: always safe to prune static duplicates, logs, browser caches
            for pid in state["profiles"]:
                if pid == active_id:
                    continue
                slots = self.cfg.profile_slot_paths(pid)
                for slot_name in ("codex_home", "config_codex"):
                    src_dir = slots[slot_name]
                    live_dir = live[slot_name]
                    if not src_dir.is_dir():
                        continue
                    _ensure_private_dir(live_dir)
                    for name in _static_shared_entry_set(slot_name):
                        dup = src_dir / name
                        if not dup.exists() and not dup.is_symlink():
                            continue
                        canonical = live_dir / name
                        if canonical.exists() or canonical.is_symlink():
                            breakdown["duplicate_static_bytes"] += _remove_path(dup)
                        else:
                            # Promote unique copy to live instead of deleting it
                            _rename_path(dup, canonical)
                res = _prune_profile_transient(slots["codex_home"], slots["config_codex"], slots["state_codex"])
                breakdown["logs_bytes"] += res["logs"]
                breakdown["browser_cache_bytes"] += res["browser_cache"]

            # 2. Active profile: prune only when Codex is stopped
            if not codex_running:
                res = _prune_profile_transient(live["codex_home"], live["config_codex"], live["state_codex"])
                breakdown["logs_bytes"] += res["logs"]
                breakdown["browser_cache_bytes"] += res["browser_cache"]
                breakdown["browser_cache_bytes"] += _remove_path(self.cfg.home / ".cache" / "Codex")
                for pattern in (CODEX_STATE_DB_RE, CODEX_THREAD_HISTORY_DB_RE, CODEX_TURN_METADATA_DB_RE, CODEX_MEMORIES_DB_RE):
                    for db_path in _find_matching_files(live["codex_home"], pattern):
                        _wal_checkpoint(db_path, vacuum=False)
                _wal_checkpoint(live["codex_home"] / "sqlite" / "codex.db", vacuum=False)

            # 3. Old pre-merge backups
            breakdown["backups_bytes"] = _prune_old_backups(self.cfg.backups_dir, keep=3)

            # 4. Optional apt cache clean
            if include_apt:
                clean_fn = self.cfg.apt_clean_fn or _default_apt_clean
                breakdown["apt_cache_bytes"] = int(clean_fn())

            # 5. Optional user download caches (never touch ~/.cache/codex-runtimes!)
            if include_user_caches:
                for name in USER_CACHE_PRUNABLE_DIRS:
                    breakdown["user_cache_bytes"] += _remove_path(self.cfg.home / ".cache" / name)

            freed_total = sum(breakdown.values())
            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload["prune"] = {
                "freed_bytes": freed_total,
                "active_pruned": not codex_running,
                "stopped_app": stopped_app,
                **breakdown,
            }
            return payload

    def update_profile(self, selector: str, name: str | None = None, note: str | None = None) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            target_id = self._resolve_profile_id(state, selector)
            profile = state["profiles"][target_id]

            if name is not None:
                clean_name = _sanitize_name(name)
                for pid, item in state["profiles"].items():
                    if pid != target_id and str(item.get("name", "")).lower() == clean_name.lower():
                        raise SwitchError(f"已存在名为「{clean_name}」的账号配置。")
                profile["name"] = clean_name
            if note is not None:
                profile["note"] = _sanitize_note(note)

            _atomic_write_json(self.cfg.state_path, state)
            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload["profile"] = next((v for v in payload["profiles"] if v["id"] == target_id), None)
            return payload

    def delete_profile(self, selector: str) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            target_id = self._resolve_profile_id(state, selector)

            if target_id == state.get("active_id"):
                raise SwitchError("不能删除当前激活中的账号，请先切换到其他账号后再删除。")
            if len(state["profiles"]) <= 1:
                raise SwitchError("至少需要保留一个账号配置。")

            removed = state["profiles"].pop(target_id)
            _atomic_write_json(self.cfg.state_path, state)
            pdir = self.cfg.profile_dir(target_id)
            if pdir.exists():
                _remove_path(pdir)

            payload = self._build_status_payload_unlocked(state, include_sizes=True)
            payload.update(
                {
                    "deleted_id": target_id,
                    "deleted_name": removed.get("name", target_id),
                }
            )
            return payload

    def stop_desktop(self) -> dict[str, Any]:
        with _FileLock(self.cfg.lock_path):
            stopped = self._ensure_codex_stopped(allow_stop=True)
            return {
                "ok": True,
                "was_running": stopped,
                "codex": self._codex_running_state(),
            }

    def resolve_codex_home(self, selector: str) -> tuple[str, Path, bool]:
        """Return (profile_id, codex_home_path, is_active) for CLI execution."""
        with _FileLock(self.cfg.lock_path):
            state = self._load_state_unlocked()
            self._recover_pending_tx_unlocked(state)
            target_id = self._resolve_profile_id(state, selector)
            is_active = target_id == state.get("active_id")
            if is_active:
                path = self.cfg.live_slot_paths()["codex_home"]
            else:
                path = self.cfg.profile_slot_paths(target_id)["codex_home"]
            _ensure_private_dir(path)
            return target_id, path, is_active


# ---------------------------------------------------------------------------
# CLI formatting & entry point
# ---------------------------------------------------------------------------

def _format_size(num_bytes: int) -> str:
    value = float(max(0, num_bytes))
    for unit in ("B", "KB", "MB", "GB", "TB"):
        if value < 1024.0 or unit == "TB":
            return f"{value:.1f} {unit}" if unit != "B" else f"{int(value)} B"
        value /= 1024.0
    return f"{num_bytes} B"


def _format_quota_cell(quota: dict[str, Any] | None) -> str:
    if not isinstance(quota, dict):
        return "-"
    parts: list[str] = []
    if quota.get("primary"):
        parts.append(f"5h:{effective_window_usage(quota['primary']):.0f}%")
    if quota.get("secondary"):
        parts.append(f"7d:{effective_window_usage(quota['secondary']):.0f}%")
    return " ".join(parts) if parts else "-"


def _print_table(status: dict[str, Any]) -> None:
    codex = status["codex"]
    disk = status["disk"]
    rec_id = status.get("recommended_id")
    mode = (status.get("settings") or {}).get("data_mode", "shared")
    ver = status.get("app_version") or {}
    ver_str = ver.get("installed") or "-"
    if ver.get("update_available") and ver.get("candidate"):
        ver_str += f" -> {ver['candidate']}"
    state_label = "运行中" if codex["running"] else "已停止"
    print(
        f"Codex: {state_label} | 版本: {ver_str} | 模式: {mode} | "
        f"共享: {_format_size(status.get('shared_size_bytes', 0))} | "
        f"剩余: {_format_size(disk['free_bytes'])} | 可回收: {_format_size(status.get('reclaimable_bytes', 0))}"
    )
    print("-" * 106)
    print(f"{'当前':<4} {'名称':<16} {'邮箱 / 登录态':<28} {'套餐':<6} {'额度(已用)':<14} {'私有空间':<10} {'自动池':<6} {'ID'}")
    print("-" * 106)
    for item in status["profiles"]:
        marker = " *  " if item["active"] else (" -> " if item["id"] == rec_id else "    ")
        email = item["email"] or ("已登录(API Key)" if item["logged_in"] else "未登录")
        if item.get("duplicate_identity"):
            email += " [重复]"
        plan = (item["plan"] or "-").upper()
        qstr = _format_quota_cell(item.get("quota"))
        size = _format_size(item["size_bytes"])
        pool = "开" if item.get("auto_pool", True) else "关"
        print(f"{marker} {item['name']:<16} {email:<28} {plan:<6} {qstr:<14} {size:<10} {pool:<6} {item['id']}")


def cli_main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        prog="codex-switch",
        description="Codex 账号切换器 V2（原地共享 + 私有切片原子切换 + 防风控脱敏 + 磁盘瘦身 + 自动切号）",
    )
    parser.add_argument("--json", action="store_true", help="以 JSON 格式输出结果")
    sub = parser.add_subparsers(dest="command")

    p_list = sub.add_parser("list", aliases=["status", "ls"], help="查看全部账号配置与当前状态")
    p_list.add_argument("--no-sizes", action="store_true", help="跳过目录体积统计以加快返回速度")

    p_lim = sub.add_parser("limits", aliases=["quota"], help="实时查询账号 5h/7d 额度窗口")
    p_lim.add_argument("selector", nargs="?", default=None, help="可选：只查询指定账号")

    p_new = sub.add_parser("new", aliases=["add", "create"], help="新建空白隔离账号配置")
    p_new.add_argument("name", help="账号显示名称")
    p_new.add_argument("--note", default="", help="可选备注")
    p_new.add_argument("--no-copy-prefs", action="store_true", help="不继承常用偏好")
    p_new.add_argument("--no-copy-skills", action="store_true", help="不复制 AGENTS.md 与 skills")
    p_new.add_argument("--switch", action="store_true", help="创建后立即切换")
    p_new.add_argument("--no-stop", action="store_true", help="若 Codex 运行中则拒绝自动停止")

    p_use = sub.add_parser("use", aliases=["switch"], help="切换当前激活账号")
    p_use.add_argument("selector", help="目标账号名称、邮箱或 ID")
    p_use.add_argument("--no-stop", action="store_true", help="若 Codex 运行中则拒绝自动停止")
    p_use.add_argument("--expect-active", default=None, help="仅当当前激活账号 ID 一致时才切换")

    p_next = sub.add_parser("next", aliases=["best"], help="切换到额度最充裕的备用账号")
    p_next.add_argument("--no-stop", action="store_true", help="若 Codex 运行中则拒绝自动停止")

    p_ren = sub.add_parser("rename", help="修改账号名称或备注")
    p_ren.add_argument("selector", help="目标账号名称、邮箱或 ID")
    p_ren.add_argument("new_name", nargs="?", default=None, help="新名称")
    p_ren.add_argument("--note", default=None, help="新备注")

    p_del = sub.add_parser("delete", aliases=["rm"], help="删除非激活账号配置")
    p_del.add_argument("selector", help="目标账号名称、邮箱或 ID")
    p_del.add_argument("--yes", action="store_true", help="确认删除（必填）")

    p_set = sub.add_parser("settings", help="查看或修改全局设置")
    p_set.add_argument("--data-mode", choices=VALID_DATA_MODES, default=None)
    p_set.add_argument("--auto-prune", default=None)
    p_set.add_argument("--auto-update", default=None)
    p_set.add_argument("--auto-switch", default=None)
    p_set.add_argument("--threshold-5h", type=int, default=None)
    p_set.add_argument("--threshold-7d", type=int, default=None)
    p_set.add_argument("--interval", type=int, default=None)
    p_set.add_argument("--policy", choices=VALID_POLICIES, default=None)
    p_set.add_argument("--notify-only", default=None)

    p_pool = sub.add_parser("set-pool", help="设置账号是否参与自动切号池")
    p_pool.add_argument("selector", help="目标账号名称、邮箱或 ID")
    p_pool.add_argument("enabled", help="on/off")

    p_merge = sub.add_parser("merge-shared", help="无损合并各账号历史与项目到共享区并脱敏")
    p_merge.add_argument("--no-stop", action="store_true", help="若 Codex 运行中则拒绝自动停止")

    sub.add_parser("sanitize", help="按最新脱敏规则重洗共享会话与缓存（消除跨号不可重放状态）")

    p_prune = sub.add_parser("prune", help="清理重复静态资源、日志与缓存")
    p_prune.add_argument("--apt", action="store_true", help="同时执行 apt-get clean")
    p_prune.add_argument("--user-caches", action="store_true", help="同时清理 tool-downloads 与 pip 缓存")
    p_prune.add_argument("--stop", action="store_true", help="如 Codex 运行中则先停止以便彻底清理")

    p_chk = sub.add_parser("check-auto", help="检查是否达到自动切号阈值")
    p_chk.add_argument("--refresh-live", action="store_true", help="先刷新当前激活账号实时额度")

    p_ver = sub.add_parser("app-version", help="查询 Codex 已装版本与官方源候选版本")
    p_ver.add_argument("--refresh", action="store_true", help="轻量刷新官方源索引")
    p_ver.add_argument("--with-status", action="store_true", help="返回含刷新后 app_version 的完整状态")

    sub.add_parser("stop", help="安全停止运行中的 Codex 桌面服务")

    p_exec = sub.add_parser("exec", help="使用指定账号的 CODEX_HOME 运行 Codex CLI")
    p_exec.add_argument("selector", help="目标账号名称、邮箱或 ID")
    p_exec.add_argument("args", nargs=argparse.REMAINDER, help="传给 codex CLI 的参数")

    p_dev = sub.add_parser("login-device", help="在终端通过设备码登录指定账号")
    p_dev.add_argument("selector", help="目标账号名称、邮箱或 ID")

    args = parser.parse_args(argv)
    cmd = args.command or "list"
    manager = ProfileManager()

    try:
        if cmd in ("list", "status", "ls"):
            res = manager.get_status(include_sizes=not bool(getattr(args, "no_sizes", False)))
            print(json.dumps(res, ensure_ascii=False, indent=2)) if args.json else _print_table(res)
            return 0

        if cmd in ("limits", "quota"):
            res = manager.refresh_quota(selector=args.selector)
            print(json.dumps(res, ensure_ascii=False, indent=2)) if args.json else _print_table(res)
            return 0

        if cmd in ("new", "add", "create"):
            res = manager.create_profile(
                name=args.name,
                note=args.note,
                copy_prefs=not args.no_copy_prefs,
                copy_skills=not args.no_copy_skills,
                switch_now=bool(args.switch),
                stop_if_running=not args.no_stop,
            )
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                created = res["created"]
                print(f"已创建: {created['name']} ({created['id']})")
            return 0

        if cmd in ("use", "switch"):
            res = manager.switch_profile(
                args.selector,
                stop_if_running=not args.no_stop,
                expect_active=args.expect_active,
            )
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            elif res.get("skipped"):
                print("当前激活账号已变化，已跳过本次切换。")
            else:
                active = res["active_profile"]
                print(f"当前已为「{active['name']}」" if not res["changed"] else f"已切换至: {active['name']}")
            return 0

        if cmd in ("next", "best"):
            res = manager.switch_to_best(stop_if_running=not args.no_stop)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(f"已切换至推荐账号: {res['active_profile']['name']}")
            return 0

        if cmd == "rename":
            if args.new_name is None and args.note is None:
                raise SwitchError("请提供新名称或 --note 参数。")
            res = manager.update_profile(args.selector, name=args.new_name, note=args.note)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(f"已更新: {res['profile']['name']}")
            return 0

        if cmd in ("delete", "rm"):
            if not args.yes:
                raise SwitchError("删除操作不可恢复，请附加 --yes 确认删除。")
            res = manager.delete_profile(args.selector)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(f"已删除: {res['deleted_name']}")
            return 0

        if cmd == "settings":
            res = manager.update_settings(
                data_mode=args.data_mode,
                auto_prune_on_switch=_parse_bool_flag(args.auto_prune) if args.auto_prune is not None else None,
                auto_update_on_switch=_parse_bool_flag(args.auto_update) if args.auto_update is not None else None,
                auto_switch_enabled=_parse_bool_flag(args.auto_switch) if args.auto_switch is not None else None,
                threshold_5h=args.threshold_5h,
                threshold_7d=args.threshold_7d,
                interval_sec=args.interval,
                policy=args.policy,
                notify_only=_parse_bool_flag(args.notify_only) if args.notify_only is not None else None,
            )
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(json.dumps(res["settings"], ensure_ascii=False, indent=2))
            return 0

        if cmd == "set-pool":
            res = manager.set_profile_pool(args.selector, _parse_bool_flag(args.enabled))
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print("已更新自动切号池状态。")
            return 0

        if cmd == "merge-shared":
            res = manager.merge_profiles_to_shared(stop_if_running=not args.no_stop)
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                m = res["merge"]
                print(
                    f"合并完成: {m['profiles_merged']} 个备用号 | 新增线程 {m['threads_added']} "
                    f"| 总线程 {m['total_threads']} | 去重项目 {m['projects_deduped']} "
                    f"| 释放 {_format_size(m['freed_bytes'])}"
                )
            return 0

        if cmd == "sanitize":
            res = manager.sanitize_shared()
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                s = res["sanitized"]
                print(
                    f"脱敏完成: 扫描 {s['rollouts_scanned']} | 重写 {s['rollouts_sanitized']} "
                    f"| 跳过 {s['rollouts_skipped']} | SQLite 条目 {s['thread_items_scrubbed']}"
                )
            return 0

        if cmd == "prune":
            res = manager.prune_disk(
                include_apt=bool(args.apt),
                include_user_caches=bool(args.user_caches),
                stop_if_running=bool(args.stop),
            )
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                p = res["prune"]
                print(
                    f"瘦身完成: 释放 {_format_size(p['freed_bytes'])} "
                    f"(静态副本 {_format_size(p['duplicate_static_bytes'])}, "
                    f"日志 {_format_size(p['logs_bytes'])}, "
                    f"浏览器缓存 {_format_size(p['browser_cache_bytes'])}, "
                    f"APT {_format_size(p['apt_cache_bytes'])}, "
                    f"用户缓存 {_format_size(p['user_cache_bytes'])}) | "
                    f"剩余 {_format_size(res['disk']['free_bytes'])}"
                )
            return 0

        if cmd == "check-auto":
            res = manager.check_auto_switch(refresh_live=bool(args.refresh_live))
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print(f"should_switch={res['should_switch']} deferred={res['deferred']} target={res['target_name']} reason={res['reason']}")
            return 0

        if cmd == "app-version":
            res = manager.get_app_version(
                refresh_apt=bool(args.refresh),
                with_status=bool(args.with_status),
            )
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            elif args.with_status:
                _print_table(res)
            else:
                print(f"installed={res['installed']} candidate={res['candidate']} update_available={res['update_available']}")
            return 0

        if cmd == "stop":
            res = manager.stop_desktop()
            if args.json:
                print(json.dumps(res, ensure_ascii=False, indent=2))
            else:
                print("Codex 已停止。" if res["was_running"] else "Codex 原未运行。")
            return 0

        if cmd in ("exec", "login-device"):
            _, codex_home, _ = manager.resolve_codex_home(args.selector)
            binary = manager.cfg.codex_cli_path
            if not Path(binary).is_file():
                resolved = shutil.which("codex")
                if not resolved:
                    raise SwitchError("未找到可用的 codex CLI，请先安装 Codex 应用或 CLI 后重试。")
                binary = resolved
            if cmd == "login-device":
                extra = ["login", "--device-auth"]
            else:
                extra = list(args.args)
                if extra and extra[0] == "--":
                    extra = extra[1:]
            env = dict(os.environ)
            env["CODEX_HOME"] = str(codex_home)
            proc = subprocess.run([binary, *extra], env=env, check=False)
            return int(proc.returncode)

        parser.print_help()
        return 2
    except SwitchError as exc:
        if args.json:
            print(json.dumps({"ok": False, "error": str(exc)}, ensure_ascii=False))
        else:
            print(f"错误: {exc}", file=sys.stderr)
        return 1
    except Exception as exc:
        if args.json:
            print(json.dumps({"ok": False, "error": f"内部错误：{exc}"}, ensure_ascii=False))
        else:
            print(f"内部错误: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(cli_main())
