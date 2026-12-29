"""Offline by default. Use --preview to read a grant, --submit to publish once."""

import argparse
import getpass
import json
import math
import os
import sys
import time
import warnings

from model_client import ModelClient, ModelError, validate_values


class MissingMinutes(ValueError):
    """Wait for the model's input window to warm up when watching."""


def predict(candles: list[dict]) -> dict[str, float]:
    """Replace this function with an existing local inference pipeline."""
    if len(candles) < 6:
        raise MissingMinutes("six closed minutes required")
    window = candles[-6:]
    if any(b["ts"] - a["ts"] != 60 for a, b in zip(window, window[1:])):
        raise MissingMinutes("missing source minute")
    closes = [float(bar["close"]) for bar in window]
    if not all(math.isfinite(close) and close > 0 for close in closes):
        raise ValueError("invalid close")
    change = closes[-1] / closes[0] - 1
    return {"score": 0.5 + 0.5 * math.tanh(change * 75), "change": change}


def prediction_at(candles: list[dict], end: int) -> dict[str, float]:
    """Use the same 300-bar input limit and feature checks in both modes."""
    values = predict(candles[max(0, end - 300):end])
    validate_values(values)
    return values


def synthetic() -> list[dict]:
    closes = [100, 100, 100.2, 100.3, 100.6, 101, 101.2, 101.5, 101.1, 100, 99, 98]
    return [{"ts": 1735689600 + i * 60, "close": close} for i, close in enumerate(closes)]


def events(candles: list[dict], symbol: str = "BTCUSDT") -> list[dict]:
    """Mirror the live input limit without exposing any future bars."""
    result = []
    for i, bar in enumerate(candles):
        ts = bar["ts"]
        if type(ts) is not int or ts % 60 or (i and ts <= candles[i - 1]["ts"]):
            raise ValueError("expected increasing minute opens in Unix seconds")
        close_ms = (ts + 60) * 1000
        price = float(bar["close"])
        if not 10**12 <= close_ms <= 253402300799999 or not math.isfinite(price) or price <= 0:
            raise ValueError("invalid replay timestamp or price")
        try:
            values = prediction_at(candles, i + 1)
        except MissingMinutes:
            continue
        result.append({
            "type": "external", "symbol": symbol, "model": "momentum",
            "timeMs": close_ms, "price": price, "id": f"momentum-{close_ms}",
            "features": values,
        })
    return result


def connect() -> ModelClient:
    url = os.getenv("BT_MODEL_URL", "http://127.0.0.1:8080")
    token = os.getenv("BT_MODEL_TOKEN")
    if not token:
        # Avoid falling back to visible input when no terminal is attached.
        with warnings.catch_warnings():
            warnings.simplefilter("error", getpass.GetPassWarning)
            token = getpass.getpass(f"请粘贴 {url} 的模型令牌（输入隐藏） ").strip()
    return ModelClient(url, token)


def observe(client: ModelClient, *, watch: bool, submit: bool = False) -> None:
    last_bar = -1
    while True:
        try:
            data = client.inputs()
            if data["model"] != "momentum":
                raise ValueError("示例需要 momentum 模型的令牌")
            candles = data["candles"]
            if not candles:
                raise MissingMinutes("no closed minutes available")
            values = prediction_at(candles, len(candles)) if candles[-1]["ts"] > last_bar else None
        except (ModelError, MissingMinutes) as error:
            if not watch or (isinstance(error, ModelError) and error.status != 503):
                raise
            print("等待连续的已收盘分钟线…", file=sys.stderr)
            time.sleep(5)
            continue
        if values is not None:
            last_bar = candles[-1]["ts"]
            result = {"symbol": data["symbol"], "universe": data["universe"],
                      "closedAt": last_bar + 60, "values": values}
            if submit:
                # A failed POST may already have reached the strategy. Stop
                # without retrying, even while watching for new bars.
                result["id"] = client.submit(data["timestamp"], values)
            print(json.dumps(result, allow_nan=False, indent=2), flush=True)
        if not watch:
            return
        time.sleep(5)


def main() -> None:
    parser = argparse.ArgumentParser(description="默认使用离线样本。只有 --submit 才会向策略发送信号。")
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--events", action="store_true", help="输出离线回测事件数组")
    mode.add_argument("--preview", action="store_true", help="读取行情并预览结果")
    mode.add_argument("--submit", action="store_true", help="向授权策略提交结果，可能触发实际委托")
    parser.add_argument("--watch", action="store_true", help="持续观察新收盘线，默认只预览，按 Ctrl+C 停止")
    args = parser.parse_args()
    if args.events and args.watch:
        parser.error("--watch 不能用于离线回测")
    if args.preview or args.submit or args.watch:
        try:
            observe(connect(), watch=args.watch, submit=args.submit)
        except KeyboardInterrupt:
            return
        except (getpass.GetPassWarning, EOFError):
            parser.error("无法隐藏输入，请在交互终端运行或设置 BT_MODEL_TOKEN")
        except (ModelError, ValueError, OSError) as error:
            parser.error(str(error))
    else:
        bars = synthetic()
        result = events(bars) if args.events else prediction_at(bars, len(bars))
        print(json.dumps(result, allow_nan=False, indent=2))


if __name__ == "__main__":
    # Windows pipes can default to a non-Unicode legacy code page.
    if sys.platform == "win32":
        sys.stdout.reconfigure(encoding="utf-8")
        sys.stderr.reconfigure(encoding="utf-8")
    main()
