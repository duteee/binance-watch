"""桌面界面的任务参数与执行器。只调用本目录中的历史数据工具。"""

from concurrent.futures import CancelledError
from contextlib import redirect_stderr, redirect_stdout
from dataclasses import dataclass
from datetime import date, datetime, timezone
import json
import math
from pathlib import Path
import re

import download
import maintain
from public_data import check_symbol
from quality import atomic_write
from data_proxy import normalize_proxy
from checkpoints import MANIFEST


SETTINGS = download.HERE / ".ui-settings.json"
MARKETS = {"U 本位合约  ·  USDT": "futures", "现货  ·  USDT": "spot"}
CHECKS = {"标准检查": [], "联网复核缺口": ["--verify-gaps"], "仅检查本地文件": ["--offline"]}
YEARS = {f"{n} 年": str(n) for n in (1, 2, 3, 5)}
CUSTOM = "自定义日期"
RANGES = ["7", "30", "60", "90", "180", "365", *YEARS, "全部历史", CUSTOM]
DEFAULTS = {
    "market": next(iter(MARKETS)), "days": "90", "workers": "16", "offline_workers": "4",
    "cache": str(download.HERE / "cache"), "output": str(download.HERE / "output"),
    "dataset": "", "clock": "20:00", "check": next(iter(CHECKS)), "proxy": "", "ca_file": "",
    "symbols": "", "min": "0", "max": "0", "end": "", "offline_days": "全部",
    "offline_symbols": "", "offline_end": "", "start": "", "offline_start": "",
    "include_delisted": "0", "pending": "",
}


def load_settings(path=SETTINGS):
    values = DEFAULTS.copy()
    try:
        saved = json.loads(path.read_text(encoding="utf-8"))
        if isinstance(saved, dict):
            values.update({k: v for k, v in saved.items() if k in values and isinstance(v, str)})
    except (OSError, ValueError):
        pass
    for key, choices in (("market", MARKETS), ("check", CHECKS)):
        if values[key] not in choices:
            values[key] = DEFAULTS[key]
    # 复制工具到另一系统时，不把原电脑的盘符或根路径当作相对路径使用。
    for key in ("cache", "output", "dataset", "pending"):
        try:
            if not Path(values[key]).expanduser().is_absolute():
                values[key] = DEFAULTS[key]
        except (RuntimeError, ValueError):
            values[key] = DEFAULTS[key]
    return values


def save_settings(values, path=SETTINGS):
    atomic_write(path, json.dumps(values, ensure_ascii=False, indent=2).encode())


def folder(value, label):
    if not value.strip():
        raise ValueError(f"请选择{label}")
    try:
        result = Path(value.strip()).expanduser()
    except RuntimeError:
        raise ValueError(f"无法识别{label}中的用户目录") from None
    if not result.is_absolute() or (result.exists() and not result.is_dir()):
        raise ValueError(f"{label}需要使用完整的文件夹路径")
    return result.resolve()


def integer(value, label, limit=None):
    if not value.isdecimal() or int(value) < 1 or (limit and int(value) > limit):
        raise ValueError(f"{label}应为 1 到 {limit} 的整数" if limit else f"{label}应为正整数")
    return str(int(value))


def date_options(values, prefix):
    span = values[prefix + "days"]
    argv = []
    if span in YEARS:
        argv += ["--years", YEARS[span]]
    elif span == CUSTOM:
        if not values[prefix + "start"]:
            raise ValueError("请在「更多选项」中填写开始日")
    elif span in ("全部历史", "全部"):
        if not prefix:
            argv.append("--all-history")
    else:
        argv += ["--days", integer(span, "天数")]
    dates = {}
    for key in (("start", "end") if span == CUSTOM else ("end",)):
        if raw := values[prefix + key]:
            try:
                day = date.fromisoformat(raw)
            except ValueError:
                raise ValueError("请使用 YYYY-MM-DD 格式填写日期。") from None
            if day >= datetime.now(timezone.utc).date() or day.year < 2017:
                raise ValueError("请选择自 2017 年起已经结束的 UTC 日期")
            dates[key] = day
            argv += ["--" + key, day.isoformat()]
    if len(dates) == 2 and dates["start"] > dates["end"]:
        raise ValueError("开始日不能晚于结束日")
    return argv


@dataclass(frozen=True)
class Job:
    mode: str
    argv: list[str]
    dataset: Path
    preview: bool = False


def prepare(mode, values, preview=False, resume=None):
    if resume is None:
        cache = folder(values["cache"], "原始数据目录")
        argv = ["--cache", str(cache)]
    if resume is not None:
        dataset = folder(str(resume), "未完成的下载任务")
        if mode != "download" or not (dataset / MANIFEST).is_file():
            raise ValueError(f"请选择包含 {MANIFEST} 的未完成下载目录。")
        argv = ["--resume", str(dataset), "--workers", integer(values["workers"], "下载线程数", 32), "--strict"]
    elif mode in ("audit", "update"):
        dataset = folder(values["dataset"], "已有数据集")
        if not (dataset / "report.json").is_file():
            raise ValueError("请选中包含 report.json 的 Qlib 数据集文件夹，首次下载完成后才能使用。")
        if mode == "audit":
            argv += CHECKS[values["check"]]
        else:
            argv += ["--update", "--workers", integer(values["workers"], "下载线程数", 32)]
    elif mode in ("download", "convert"):
        offline = mode == "convert"
        market = MARKETS[values["market"]]
        if offline and not (cache / market).is_dir():
            raise ValueError(f"没有找到 {market} 缓存，请选择包含该子目录的原始数据目录。")
        parent = folder(values["output"], "保存位置")
        dataset = parent / f"{market}_{datetime.now():%Y%m%d_%H%M%S_%f}"
        prefix = "offline_" if offline else ""
        argv += ["--market", market, "--workers", integer(values[prefix + "workers"], "线程数", 32),
                 "--strict"]
        if offline:
            argv.append("--offline")
        argv += date_options(values, prefix)
        historical = not offline and market == "futures" and values["include_delisted"] == "1"
        if historical:
            argv.append("--include-delisted")
        symbols = [check_symbol(s) for s in re.split(r"[\s,，]+", values[prefix + "symbols"]) if s]
        if symbols:
            argv += ["--symbols", *symbols]
        elif not offline and not historical:
            try:
                low, high = float(values["min"]), float(values["max"])
            except ValueError:
                raise ValueError("成交额上下限应为数字，0 表示不限。") from None
            if not all(math.isfinite(v) and v >= 0 for v in (low, high)) or 0 < high < low:
                raise ValueError("请检查成交额范围，0 表示不限。")
            argv += ["--min-volume", str(low), "--max-volume", str(high)]
    else:
        raise ValueError("未知任务")
    if "--offline" not in argv:
        if values.get("proxy"):
            argv += ["--proxy", normalize_proxy(values["proxy"])]
        if values.get("ca_file"):
            argv += ["--ca-file", values["ca_file"]]
    if preview:
        argv.append("--dry-run")
    if resume is None:
        argv += ["--output", str(dataset)]
    return Job(mode, argv, dataset, preview)


class LogStream:
    def __init__(self, queue):
        self.queue = queue
        self.pending = ""

    def write(self, text):
        self.pending += text
        while "\n" in self.pending:
            line, self.pending = self.pending.split("\n", 1)
            if line.strip():
                self.queue.put(("log", line.strip()))
        return len(text)

    def flush(self):
        if self.pending:
            self.queue.put(("log", self.pending))
            self.pending = ""


def execute(job, messages, cancel):
    """工作线程不接触 Tk。将进度按行交给主线程。"""
    stream = LogStream(messages)
    entry = maintain.main if job.mode in ("audit", "update") else download.main
    try:
        with redirect_stdout(stream), redirect_stderr(stream):
            code = entry(job.argv, cancel=cancel)
    except CancelledError:
        code = -1
    except (Exception, SystemExit) as exc:
        stream.write(f"任务失败  {exc}\n")
        code = 1
    finally:
        stream.flush()
    messages.put(("done", code))
