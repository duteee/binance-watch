"""UTC 日期、各交易对归档计划与下载前的空间估算。"""

from calendar import monthrange
from concurrent.futures import CancelledError
from dataclasses import dataclass
from pathlib import Path
from datetime import date, datetime, timedelta, timezone
import shutil

from archive_index import available, period_days
from public_data import archive_plan
from qlib_bin import FIELDS, MINUTES_PER_DAY, day_start


@dataclass(frozen=True)
class DatasetPlan:
    """多种构建入口共用的 UTC 范围、选币依据和逐品种边界。"""
    start: date
    end: date
    symbols: list[str]
    selection: str | dict
    listings: dict[str, int]
    catalog: dict[str, dict]
    sources: dict[str, list[Path]] | None = None


def range_start(args, end, earliest=None):
    if args.days is not None:
        if not 1 <= args.days <= end.toordinal():
            raise ValueError("天数必须为正整数且不能超出日期范围")
        start = end - timedelta(days=args.days - 1)
    elif args.years is not None:
        # 以范围右端的次日为周年界线，保留闰日。
        boundary = end + timedelta(days=1)
        year = boundary.year - args.years
        if args.years < 1 or year < 1:
            raise ValueError("年数必须为正整数且不能超出日期范围")
        start = boundary.replace(year=year, day=min(boundary.day, monthrange(year, boundary.month)[1]))
    else:
        start = args.start or earliest
    if start is None or start > end:
        raise ValueError("开始日不能晚于结束日，所选区间可能没有归档")
    if start.year < 2017:
        raise ValueError("币安数据集的开始日不得早于 2017 年，请缩短范围或选择全部历史")
    return start


def listing_day(ms):
    return datetime.fromtimestamp(ms / 1000, timezone.utc).date()


def bounds(start, end, onboard, info):
    if onboard:
        start = max(start, listing_day(onboard))
    if info.get("first"):
        start = max(start, date.fromisoformat(info["first"]))
    if info.get("last"):
        end = min(end, date.fromisoformat(info["last"]))
    return start, end


def symbol_plan(start, end, today, onboard, info, default):
    first, last = bounds(start, end, onboard, info)
    if first > last:
        return {}
    if info.get("inactive"):
        return available(info, first, last)
    if first == start and last == end and default is not None:
        return default
    return archive_plan(first, last, today)


def human_size(size):
    return f"{size / 2**30:.2f} GiB" if size >= 2**30 else f"{size / 2**20:.1f} MiB"


def estimate(args, root, dataset, today, default):
    start, end = dataset.start, dataset.end
    symbols, sources = dataset.symbols, dataset.sources
    total = ((end - start).days + 1) * MINUTES_PER_DAY
    minutes = download = files = reused = 0
    costs = {}
    cache = args.cache / args.market
    for symbol in symbols:
        if args.cancel is not None and args.cancel.is_set():
            raise CancelledError()
        info = dataset.catalog.get(symbol, {})
        onboard = dataset.listings.get(symbol)
        first, last = bounds(start, end, onboard, info)
        begin = max(day_start(first), (onboard or 0) // 60_000)
        stop = day_start(last) + MINUTES_PER_DAY
        if info.get("delivery_ms"):
            stop = min(stop, (info["delivery_ms"] + 59_999) // 60_000)
        minutes += max(0, stop - begin)
        if sources is not None:
            continue
        if args.resume and (root / ".progress" / (symbol + ".json")).is_file():
            reused += (max(0, stop - begin) + 1) * len(FIELDS) * 4
            continue
        folder = cache / symbol
        existing = {p.name for p in folder.iterdir()} if folder.is_dir() else set()
        for period in symbol_plan(start, end, today, onboard, info, default):
            name = f"{symbol}-1m-{period}.zip"
            if name in existing and name + ".CHECKSUM" in existing:
                continue
            if period not in costs:
                a, b = period_days(period)
                costs[period] = ((b - a).days + 1) * MINUTES_PER_DAY * 46
            download += info.get("files", {}).get(period, costs[period])
            files += 1
    qlib = (minutes + len(symbols)) * len(FIELDS) * 4 + total * 20
    print(f"预计最多 {minutes:,} 条分钟记录 | Qlib 约 {human_size(qlib)}")
    if sources is None:
        print(f"预计下载 {files:,} 个包，新增缓存约 {human_size(download)}（已有缓存仍需校验）")
    if reused:
        print("续传估算已扣除有检查点的交易对，校验失败的文件会重建")
    extra = qlib - reused
    print(f"预计新增磁盘占用约 {human_size(extra + download)}，实际取决于压缩率和有效区间", flush=True)
    locations = {}
    for path, required in ((root, extra), (cache, download)):
        if required:
            parent = next((p for p in (path, *path.parents) if p.exists()), None)
            if parent is None:
                raise ValueError(f"无法访问目录所在磁盘 {path}")
            device = parent.stat().st_dev
            locations[device] = (parent, required + locations.get(device, (None, 0))[1])
    for parent, required in locations.values():
        free = shutil.disk_usage(parent).free
        if free < required:
            print(f"空间可能不足  {parent} 可用 {human_size(free)}，预计需要 {human_size(required)}", flush=True)
