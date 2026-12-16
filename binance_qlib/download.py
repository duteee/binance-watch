"""独立下载币安历史分钟行情，转为 Qlib 1min 数据目录。"""

import argparse
from concurrent.futures import CancelledError, ThreadPoolExecutor, as_completed
from contextlib import ExitStack
from datetime import date, datetime, timedelta, timezone
import json
import math
from pathlib import Path
import sys
import time

from public_data import (MARKETS, archive_plan, cached_files, cached_listings, cached_rows,
                         check_symbol, discover, exchange_info, history, listing_times)
from qlib_bin import MINUTES_PER_DAY, make_calendar, write_instruments, write_symbol
from quality import atomic_write, describe, save_report
from transfers import add_network_options, transfer_pool


HERE = Path(__file__).resolve().parent


def parse_args(argv, today):
    parser = argparse.ArgumentParser(description=__doc__)
    add_network_options(parser)
    parser.add_argument("--market", choices=MARKETS, default="spot", help="现货（默认）或 U 本位合约")
    parser.add_argument("--days", type=int, help="完整 UTC 天数，下载默认 30，离线默认全部缓存")
    parser.add_argument("--end", type=date.fromisoformat,
                        help="最后一个 UTC 日（含），YYYY-MM-DD，下载默认昨天，离线默认缓存末日")
    parser.add_argument("--min-volume", type=float, default=200_000, help="24h 成交额下限，单位 USDT")
    parser.add_argument("--max-volume", type=float, default=5_000_000, help="24h 成交额上限，0 表示不限")
    parser.add_argument("--symbols", nargs="+", type=check_symbol, help="指定完整交易对，跳过自动筛选")
    parser.add_argument("--workers", type=int, help="下载线程数，默认 16，范围 1–32。离线时为转换线程数，默认 4")
    parser.add_argument("--cache", type=Path, default=HERE / "cache", help="原始数据缓存根目录")
    parser.add_argument("--offline", action="store_true", help="仅转换所选市场的本地缓存，不联网、不筛选成交额")
    parser.add_argument("--output", type=Path, help="新的 Qlib 数据目录，默认在脚本旁的 output 下新建")
    parser.add_argument("--dry-run", action="store_true", help="只确认范围和交易对数量，不下载 K 线")
    parser.add_argument("--strict", action="store_true", help="存在分钟缺口或起点待核实时返回退出码 2")
    args = parser.parse_args(argv)
    if not args.offline:
        if args.days is None:
            args.days = 30
        if args.end is None:
            args.end = today - timedelta(days=1)
    if args.end and args.end >= today:
        parser.error("--end 必须是已经结束的 UTC 日期")
    if args.days is not None and not 1 <= args.days <= 366:
        parser.error("--days 应为 1 到 366")
    if args.workers is None:
        args.workers = 4 if args.offline else 16
    if not 1 <= args.workers <= 32:
        parser.error("--workers 应为 1 到 32")
    if not all(math.isfinite(v) and v >= 0 for v in (args.min_volume, args.max_volume)):
        parser.error("成交额上下限必须是非负有限数")
    if 0 < args.max_volume < args.min_volume:
        parser.error("成交额上限小于下限")
    return args


def offline_plan(args):
    index = cached_files(args.cache, args.market, args.symbols)
    end = args.end or max(items[-1][1] for items in index.values())
    if args.days:
        start = end - timedelta(days=args.days - 1)
    else:
        start = min(items[0][0] for items in index.values())
    sources = {}
    for symbol, items in index.items():
        paths = [path for first, last, path in items if first <= end and last >= start]
        if paths:
            sources[symbol] = paths
    if not sources:
        raise ValueError("指定日期范围内没有可转换的缓存")
    return start, end, sources


def main(argv=None, *, cancel=None):
    now = datetime.now(timezone.utc)
    args = parse_args(argv, now.date())
    args.cancel = cancel
    with transfer_pool(args) as downloads:
        return run(args, now, downloads)


def run(args, now, downloads):
    listings = cached_listings(args.cache, args.market)
    sources = None
    if args.offline:
        start, end, sources = offline_plan(args)
        symbols = sorted(sources)
        selection = "offline"
    else:
        end = args.end
        start = end - timedelta(days=args.days - 1)
        pairs = None
        if not args.symbols or (args.market == "futures" and not args.dry_run):
            pairs = exchange_info(args.market, pool=downloads)
            listings.update(listing_times(pairs))
        if args.symbols:
            symbols = sorted(set(args.symbols))
            selection = "explicit"
        else:
            symbols = discover(args.market, args.min_volume, args.max_volume, pairs, pool=downloads)
            selection = {"min_quote_volume_24h": args.min_volume, "max_quote_volume_24h": args.max_volume}
    if not symbols:
        raise ValueError("未找到符合条件的交易对")
    root = args.output or HERE / "output" / f"{args.market}_{start}_{end}_{now:%Y%m%dT%H%M%SZ}"
    code = build_dataset(args, root, now, start, end, symbols, selection, listings, downloads, sources)
    if code == 2 and not args.strict:
        return 0
    return code


def build_dataset(args, root, now, start, end, symbols, selection, listings, downloads, sources=None, previous=None):
    old_items = {}
    old_size = 0
    resume = start
    if previous:
        old_root, old_report = previous
        old_items = {item["symbol"]: item for item in old_report["symbols"]}
        resume = date.fromisoformat(old_report["end_utc"]) + timedelta(days=1)
        old_size = (resume - start).days * MINUTES_PER_DAY
    converters = args.workers
    if not args.offline:
        plan = archive_plan(resume, end, now.date())
        converters = min(args.workers, max(4, math.ceil(args.workers / max(1, len(plan)))))
    print(f"{args.market} | UTC {start} 至 {end} | {len(symbols)} 个交易对", flush=True)
    converters = min(converters, len(symbols))
    if not args.offline:
        print(f"下载线程上限 {args.workers} | 新增区间每个交易对最多计划 {len(plan)} 个归档文件")
    print(f"转换线程上限 {converters}")
    print(f"原始数据目录 {(args.cache / args.market).resolve()}")
    print(f"Qlib 输出目录 {root.resolve()}", flush=True)
    if args.dry_run:
        return 0

    root.mkdir(parents=True, exist_ok=True)
    if any(root.iterdir()):
        raise ValueError(f"输出目录非空，请为 --output 指定新目录或空目录 {root}")
    if not args.offline and listings:
        directory = args.cache / args.market
        directory.mkdir(parents=True, exist_ok=True)
        atomic_write(directory / "onboard.json", json.dumps(listings).encode())
    calendar = make_calendar(root, start, end)

    def convert(symbol):
        if args.cancel is not None and args.cancel.is_set():
            raise CancelledError()
        onboard = listings.get(symbol)
        base = None
        if args.offline:
            rows = cached_rows(sources[symbol])
        else:
            since = start
            if old_items.get(symbol, {}).get("rows"):
                base = (old_root, old_items[symbol], old_size)
                since = resume
            if onboard:
                since = max(since, datetime.fromtimestamp(onboard / 1000, timezone.utc).date())
            jobs = plan if since == resume else archive_plan(since, end, now.date())
            rows = history(args.cache, args.market, symbol, jobs, downloads)
        return write_symbol(root, symbol, rows, start, calendar, onboard, base)

    results = []
    initial_bytes = downloads.received if downloads else 0
    started = time.monotonic()
    with ExitStack() as stack:
        pool = ThreadPoolExecutor(max_workers=converters, thread_name_prefix="qlib")
        # 中断时取消尚未开始的交易对，等待当前转换完成后再关闭下载池。
        stack.callback(pool.shutdown, cancel_futures=True)
        pending = {pool.submit(convert, symbol): symbol for symbol in symbols}
        for future in as_completed(pending):
            if args.cancel is not None and args.cancel.is_set():
                raise CancelledError()
            symbol = pending[future]
            try:
                result = future.result()
            except Exception as exc:
                # 单个交易对出错不影响其他下载，错误在报告和退出码中保留。
                result = {"symbol": symbol, "status": "error", "error": str(exc)}
            status = describe(result)
            results.append(result)
            if downloads:
                mib = (downloads.received - initial_bytes) / (1024 * 1024)
                elapsed = max(time.monotonic() - started, 0.001)
                status += f" | 累计下载 {mib:.1f} MiB，平均 {mib / elapsed:.2f} MiB/s"
            print(f"[{len(results)}/{len(symbols)}] {symbol} {status}", flush=True)

    results.sort(key=lambda item: item["symbol"])
    write_instruments(root, results)
    report = {
        "started_utc": now.isoformat(), "market": args.market, "frequency": "1min",
        "start_utc": str(start), "end_utc": str(end), "selection": selection,
        "symbols": results, "cache": str(args.cache.resolve()),
    }
    code = save_report(root, report, show_paths=not previous)
    success = sum(bool(r.get("rows")) for r in results)
    print(f"已写入 {success}/{len(symbols)} 个交易对")
    if success and not previous:
        print(f"Qlib provider_uri = {root.resolve()}")
    return code


if __name__ == "__main__":
    if sys.platform == "win32":
        # 重定向到 Windows 管道时默认编码可能不支持中文交易对名称。
        sys.stdout.reconfigure(encoding="utf-8")
        sys.stderr.reconfigure(encoding="utf-8")
    try:
        sys.exit(main())
    except (OSError, ValueError, KeyError, OverflowError) as exc:
        sys.exit(f"处理失败 {exc}")
