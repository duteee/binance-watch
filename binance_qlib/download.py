"""独立下载币安历史分钟行情，转为 Qlib 1min 数据目录。"""

import argparse
from datetime import date, datetime, timedelta, timezone
import math
from pathlib import Path
import sys

import archive_index
import checkpoints
from dataset_builder import build_dataset
from planning import DatasetPlan, bounds, range_start
from public_data import (MARKETS, cached_ends, cached_files, cached_listings,
                         check_symbol, discover, exchange_info, listing_times, settlements)
from transfers import add_network_options, transfer_pool


HERE = Path(__file__).resolve().parent


def parse_args(argv, today):
    parser = argparse.ArgumentParser(description=__doc__)
    add_network_options(parser)
    parser.add_argument("--market", choices=MARKETS, help="现货（默认）或 U 本位合约")
    span = parser.add_mutually_exclusive_group()
    span.add_argument("--days", type=int, help="完整 UTC 天数，下载默认 30，离线默认全部缓存")
    span.add_argument("--years", type=int, help="向前取完整年数，包含闰日")
    span.add_argument("--start", type=date.fromisoformat, help="首个 UTC 日（含），YYYY-MM-DD")
    span.add_argument("--all-history", action="store_true", help="从所选交易对最早的可用归档开始")
    parser.add_argument("--end", type=date.fromisoformat,
                        help="最后一个 UTC 日（含），YYYY-MM-DD，下载默认昨天，离线默认缓存末日")
    parser.add_argument("--min-volume", type=float, help="24h 成交额下限，单位 USDT")
    parser.add_argument("--max-volume", type=float, help="24h 成交额上限，0 表示不限")
    parser.add_argument("--include-delisted", action="store_true", help="纳入 U 本位历史合约归档，不按今日成交额筛选")
    parser.add_argument("--symbols", nargs="+", type=check_symbol, help="指定完整交易对，跳过自动筛选")
    parser.add_argument("--workers", type=int, help="下载线程数，默认 16，范围 1–32。离线时为转换线程数，默认 4")
    parser.add_argument("--cache", type=Path, help="原始数据缓存根目录")
    parser.add_argument("--offline", action="store_true", help="仅转换所选市场的本地缓存，不联网、不筛选成交额")
    parser.add_argument("--output", type=Path, help="新的 Qlib 数据目录，默认在脚本旁的 output 下新建")
    parser.add_argument("--resume", type=Path, help="继续指定输出目录中未完成的下载，沿用原范围、名单和缓存")
    parser.add_argument("--dry-run", action="store_true", help="只确认范围和交易对数量，不下载 K 线")
    parser.add_argument("--strict", action="store_true", help="存在分钟缺口或边界待核实时返回退出码 2")
    args = parser.parse_args(argv)
    if args.resume and (args.offline or args.include_delisted or args.all_history or any(v is not None for v in (
            args.output, args.cache, args.market, args.symbols, args.start, args.end, args.days, args.years,
            args.min_volume, args.max_volume))):
        parser.error("--resume 直接使用原任务，只能另设线程、代理、证书、预览和严格检查选项")
    args.market = args.market or "spot"
    args.cache = args.cache or HERE / "cache"
    if args.include_delisted and (args.offline or args.market != "futures" or args.min_volume or args.max_volume):
        parser.error("--include-delisted 仅适用于 U 本位合约下载，成交额上下限需留空或设为 0")
    if args.min_volume is None:
        args.min_volume = 0 if args.include_delisted else 200_000
    if args.max_volume is None:
        args.max_volume = 0 if args.include_delisted else 5_000_000
    if not args.offline:
        if args.days is None and args.years is None and not args.start and not args.all_history:
            args.days = 30
        if args.end is None:
            args.end = today - timedelta(days=1)
    if args.end and args.end >= today:
        parser.error("--end 必须是已经结束的 UTC 日期")
    try:
        range_start(args, args.end or today - timedelta(days=1), date(2017, 1, 1))
    except ValueError as exc:
        parser.error(str(exc))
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
    start = range_start(args, end, min(items[0][0] for items in index.values()))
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


def online_plan(args, listings, downloads):
    end = args.end
    start = None if args.all_history else range_start(args, end)
    long_range = args.all_history or (end - start).days >= 365
    pairs = None
    if not args.symbols or (args.market == "futures" and (
            not args.dry_run or args.include_delisted or long_range)):
        pairs = exchange_info(args.market, pool=downloads)
        listings.update(listing_times(pairs))
    active = set()
    if args.market == "futures":
        active = {check_symbol(s["symbol"]) for s in pairs or []
                  if s["status"] == "TRADING" and s["quoteAsset"] == "USDT"}
    if args.include_delisted:
        symbols = set(args.symbols) if args.symbols else active | archive_index.futures_symbols(downloads)
        selection = {"include_delisted": True, "explicit": bool(args.symbols)}
    elif args.symbols:
        symbols = set(args.symbols)
        selection = "explicit"
    else:
        symbols = set(discover(args.market, args.min_volume, args.max_volume, pairs, pool=downloads))
        selection = {"min_quote_volume_24h": args.min_volume, "max_quote_volume_24h": args.max_volume}
    inactive = symbols - active if pairs is not None and args.market == "futures" else set()
    catalog = settlements(pairs or [], inactive=inactive, listings=listings,
                          cached=cached_ends(args.cache, args.market)) if inactive else {}
    query = inactive - catalog.keys()
    if args.all_history:
        query |= symbols - catalog.keys()
    if long_range:
        query |= symbols - listings.keys()
    indexed = archive_index.lookup(args.market, sorted(query), inactive, downloads)
    for symbol, info in indexed.items():
        catalog[symbol] = {**info, **catalog.get(symbol, {})}
    missing = inactive - catalog.keys()
    if missing and args.symbols:
        raise ValueError(f"找不到历史分钟归档 {sorted(missing)}")
    if missing:
        print(f"目录中有 {len(missing)} 个非在市合约缺少 1 分钟归档，已跳过 {', '.join(sorted(missing))}")
    symbols -= missing
    if args.all_history:
        earliest = [bounds(date(2017, 1, 1), end, listings.get(s), catalog.get(s, {}))[0]
                    for s in symbols if s in catalog or s in listings]
        if not earliest:
            raise ValueError("所选交易对没有可用的历史归档或上线时间")
        start = range_start(args, end, min(earliest))
    def overlaps(symbol):
        info = catalog.get(symbol, {})
        first, last = bounds(start, end, listings.get(symbol), info)
        return first <= last and (not info.get("inactive") or bool(archive_index.available(info, first, last)))

    if args.include_delisted or args.all_history or inactive:
        symbols = {s for s in symbols if overlaps(s)}
    if args.include_delisted or inactive:
        print(f"其中 {len(symbols & inactive)} 个为当前未交易的合约，使用历史归档，不按今日成交额筛选")
    return DatasetPlan(start, end, sorted(symbols), selection, listings,
                       {s: catalog[s] for s in symbols if s in catalog})


def run(args, now, downloads):
    if args.resume:
        task = checkpoints.load_task(args.resume, now.date())
        args.market, args.cache, args.output = task["market"], Path(task["cache"]), args.resume
        plan = DatasetPlan(date.fromisoformat(task["start"]), date.fromisoformat(task["end"]),
                           task["symbols"], task["selection"], task["listings"], task["catalog"])
    else:
        listings = cached_listings(args.cache, args.market)
        if args.offline:
            start, end, sources = offline_plan(args)
            plan = DatasetPlan(start, end, sorted(sources), "offline", listings,
                               cached_ends(args.cache, args.market), sources)
        else:
            plan = online_plan(args, listings, downloads)
    if not plan.symbols:
        raise ValueError("未找到符合条件的交易对")
    root = args.output or HERE / "output" / f"{args.market}_{plan.start}_{plan.end}_{now:%Y%m%dT%H%M%SZ}"
    code = build_dataset(args, root, now, plan, downloads)
    if code == 2 and not args.strict:
        return 0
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
