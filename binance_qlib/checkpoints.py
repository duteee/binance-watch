"""首次联网下载的固定任务清单和逐交易对检查点。"""

from contextlib import contextmanager
from datetime import date
import hashlib
import json
from pathlib import Path

from archive_index import period_days
from dataset_files import writer
from public_data import MARKETS, check_symbol
from qlib_bin import FIELDS
from quality import atomic_write


MANIFEST = ".download.json"


def save_task(root, args, dataset):
    task = dict(version=1, market=args.market, cache=str(args.cache.resolve()),
                start=str(dataset.start), end=str(dataset.end), symbols=dataset.symbols,
                selection=dataset.selection, catalog=dataset.catalog,
                listings={s: dataset.listings[s] for s in dataset.symbols if s in dataset.listings})
    atomic_write(root / MANIFEST, json.dumps(task, ensure_ascii=False).encode())
    (root / ".progress").mkdir(exist_ok=True)
    print(f"中断后可继续下载  --resume \"{root.resolve()}\"", flush=True)


def load_task(root, today):
    path = root / MANIFEST
    if not path.is_file() or path.is_symlink():
        raise ValueError(f"未找到未完成的下载任务，请选择含 {MANIFEST} 的目录")
    task = json.loads(path.read_text(encoding="utf-8"))
    symbols = task["symbols"]
    if (task["version"] != 1 or task["market"] not in MARKETS or not Path(task["cache"]).is_absolute()
            or not symbols or len(set(symbols)) != len(symbols) or any(check_symbol(s) != s for s in symbols)
            or not date(2017, 1, 1) <= date.fromisoformat(task["start"]) <= date.fromisoformat(task["end"]) < today):
        raise ValueError("下载任务清单无效")
    for info in task["catalog"].values():
        for period in info.get("files", {}):
            first, _ = period_days(period)
            if period not in (str(first), str(first)[:7]):
                raise ValueError("下载任务中有无效的归档日期")
    # 恢复时只允许重建本工具生成的路径，避免通过目录链接覆盖其他文件。
    for folder in ("calendars", "features", "instruments", ".progress"):
        target = root / folder
        if target.resolve() != root.resolve() / folder:
            raise ValueError(f"拒绝写入链接路径 {target}")
    for symbol in symbols:
        target = root / "features" / symbol.lower()
        if target.resolve() != root.resolve() / "features" / symbol.lower():
            raise ValueError(f"拒绝写入链接路径 {target}")
    return task


@contextmanager
def exclusive(root, *, new=False):
    """锁内确认任务仍然有效，再创建或使用交易对检查点。"""
    with writer(root, require_empty=new):
        if not new and not (root / MANIFEST).is_file():
            raise ValueError("该下载任务已完成")
        progress = root / ".progress"
        if not new:
            progress.mkdir(exist_ok=True)
        yield
        if not (root / MANIFEST).exists() and not any(progress.iterdir()):
            progress.rmdir()


def record(root, result):
    if result.get("rows"):
        path = root / ".progress" / (result["symbol"] + ".json")
        atomic_write(path, json.dumps(result, ensure_ascii=False).encode())


def verified(root, symbol):
    path = root / ".progress" / (symbol + ".json")
    if not path.is_file():
        return None
    try:
        item = json.loads(path.read_text(encoding="utf-8"))
        if item["symbol"] != symbol or not item.get("rows"):
            return None
        for field in FIELDS:
            column = root / "features" / symbol.lower() / f"{field}.1min.bin"
            if hashlib.sha256(column.read_bytes()).hexdigest() != item["sha256"][field]:
                return None
        return item
    except (ValueError, KeyError, TypeError, OSError):
        return None


def finish(root, symbols):
    (root / MANIFEST).unlink()
    for symbol in symbols:
        (root / ".progress" / (symbol + ".json")).unlink(missing_ok=True)
