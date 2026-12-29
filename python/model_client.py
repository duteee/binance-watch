"""A standalone, standard-library client for a single model grant (Python 3.10+)."""

from __future__ import annotations

import http.client
import ipaddress
import json
import os
import re
import sys
from urllib.parse import urlsplit


class ModelError(RuntimeError):
    """Request rejected or an unexpected server response was received."""

    def __init__(self, message: str, status: int | None = None):
        super().__init__(message)
        self.status = status


def validate_values(values: dict[str, float]) -> None:
    if not isinstance(values, dict) or not 1 <= len(values) <= 32:
        raise ValueError("expected 1 to 32 features")
    for key, value in values.items():
        if not isinstance(key, str) or not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]{0,31}", key):
            raise ValueError("invalid feature name")
        if type(value) not in (int, float) or not -sys.float_info.max <= value <= sys.float_info.max:
            raise ValueError("expected finite numbers")


class ModelClient:
    def __init__(self, url: str, token: str, timeout: float = 10.0):
        origin = urlsplit(url)
        if (
            not origin.hostname or origin.scheme not in ("http", "https")
            or origin.username is not None or origin.path not in ("", "/")
            or origin.query or origin.fragment or origin.port == 0
            or any(ord(c) <= 32 or c == "\\" for c in url)
        ):
            raise ValueError("expected a terminal origin with no credentials, path or query")
        if origin.scheme == "http" and origin.hostname != "localhost":
            if not ipaddress.ip_address(origin.hostname).is_loopback:
                raise ValueError("HTTPS required outside loopback")
        if not re.fullmatch(r"btm_[A-Z2-7]{52,}", token):
            raise ValueError("expected a model token")
        self._token = token
        self._origin = origin
        self._timeout = timeout

    @classmethod
    def from_env(cls) -> ModelClient:
        return cls(os.getenv("BT_MODEL_URL", "http://127.0.0.1:8080"), os.environ["BT_MODEL_TOKEN"])

    def _request(self, payload: dict | None) -> dict:
        # Connect directly to the configured origin. Never send the credential
        # to a redirect destination or a proxy inherited from the environment.
        origin = self._origin
        transport = http.client.HTTPSConnection if origin.scheme == "https" else http.client.HTTPConnection
        connection = transport(origin.hostname, origin.port, timeout=self._timeout)
        headers = {"Authorization": f"Bearer {self._token}", "Accept": "application/json"}
        try:
            if payload is None:
                connection.request("GET", "/api/model/input", headers=headers)
            else:
                headers["Content-Type"] = "application/json"
                body = json.dumps(payload, allow_nan=False, separators=(",", ":"))
                if len(body) > 8192:
                    raise ValueError("model request exceeds 8192 bytes")
                connection.request("POST", "/api/model/output", body, headers)
            response = connection.getresponse()
            if response.status != 200:
                raise ModelError(f"model endpoint returned HTTP {response.status}", response.status)
            data = response.read(512 * 1024 + 1)
            if len(data) > 512 * 1024:
                raise ModelError("model response too large")
            result = json.loads(data)
            if not isinstance(result, dict):
                raise ModelError("invalid model response")
            return result
        finally:
            connection.close()

    def inputs(self) -> dict:
        return self._request(None)

    def submit(self, timestamp: int, values: dict[str, float]) -> str:
        """Submit one observation. Never retry automatically after a timeout."""
        if type(timestamp) is not int or not 0 < timestamp < 2**63:
            raise ValueError("expected Unix seconds from inputs()")
        validate_values(values)
        result = self._request({"timestamp": timestamp, "values": values})
        if result.get("ok") is not True or not result.get("id"):
            raise ModelError("missing model receipt")
        return result["id"]
