"""下载、断点续传和增量维护共用的分钟数据转换流程。"""

from concurrent.futures import CancelledError, ThreadPoolExecutor, as_completed
from contextlib import ExitStack
from datetime import date, timedelta
import json
import math
import time

import checkpoints
from dataset_files import writer
from planning import DatasetPlan, estimate, symbol_plan
from public_data import archive_plan, cached_ends, cached_rows, history
from qlib_bin import MINUTES_PER_DAY, make_calendar, write_instruments, write_symbol
from quality import atomic_write, describe, save_report


def build_dataset(args, root, now, dataset: DatasetPlan, downloads, *, previous=None):
    start, end, symbols = dataset.start, dataset.end, dataset.symbols
    listings, catalog = dataset.listings, dataset.catalog
    resumable = not args.offline and not previous
    continuing = resumable and args.resume is not None
    old_items = {}
    old_size = 0
    resume = start
    if previous:
        old_root, old_report = previous
        old_items = {item["symbol"]: item for item in old_report["symbols"]}
        resume = date.fromisoformat(old_report["end_utc"]) + timedelta(days=1)
        old_size = (resume - start).days * MINUTES_PER_DAY
    converters = args.workers
    plan = None
    if not args.offline:
        plan = archive_plan(resume, end, now.date())
        converters = min(args.workers, max(4, math.ceil(args.workers / max(1, len(plan)))))
    print(f"{args.market} | UTC {start} 至 {end} | {len(symbols)} 个交易对", flush=True)
    # 每个转换线程同时保留七列 float32、记录掩码和写盘缓冲。
    bytes_per_symbol = ((end - start).days + 1) * MINUTES_PER_DAY * 44
    converters = min(converters, len(symbols), max(1, (512 * 2**20) // bytes_per_symbol))
    if not args.offline:
        print(f"下载线程上限 {args.workers} | 通用计划 {len(plan)} 个归档时段，按各品种有效期调整")
    print(f"转换线程上限 {converters}")
    print(f"原始数据目录 {(args.cache / args.market).resolve()}")
    print(f"Qlib 输出目录 {root.resolve()}", flush=True)
    if not previous:
        estimate(args, root, dataset, now.date(), plan)
    if args.dry_run:
        return 0

    root.mkdir(parents=True, exist_ok=True)
    with ExitStack() as stack:
        if resumable:
            stack.enter_context(checkpoints.exclusive(root, new=not continuing))
        elif not previous:
            stack.enter_context(writer(root, require_empty=True))
        if resumable and not continuing:
            checkpoints.save_task(root, args, dataset)
        if not args.offline and not continuing and (listings or catalog or args.market == "futures"):
            directory = args.cache / args.market
            directory.mkdir(parents=True, exist_ok=True)
            if listings:
                atomic_write(directory / "onboard.json", json.dumps(listings).encode())
            if args.market == "futures":
                ends = cached_ends(args.cache, args.market)
                for symbol in symbols:
                    info = catalog.get(symbol, {})
                    if info.get("last"):
                        ends[symbol] = {k: info[k] for k in ("last", "delivery_ms") if k in info}
                    else:
                        ends.pop(symbol, None)
                atomic_write(directory / "ends.json", json.dumps(ends).encode())

        def convert(symbol):
            if args.cancel is not None and args.cancel.is_set():
                raise CancelledError()
            if continuing and (item := checkpoints.verified(root, symbol)):
                return item, True
            onboard = listings.get(symbol)
            info = catalog.get(symbol, {})
            base = None
            if args.offline:
                rows = cached_rows(dataset.sources[symbol])
            else:
                since = start
                if old_items.get(symbol, {}).get("rows"):
                    base = (old_root, old_items[symbol], old_size)
                    since = resume
                jobs = symbol_plan(since, end, now.date(), onboard, info, plan if since == resume else None)
                rows = history(args.cache, args.market, symbol, jobs, downloads,
                               indexed=bool(info.get("inactive"))) if jobs else ()
            result = write_symbol(root, symbol, rows, start, calendar, onboard, base,
                                  info.get("last"), info.get("delivery_ms"))
            if resumable:
                checkpoints.record(root, result)
            return result, False

        results = []
        initial_bytes = downloads.received if downloads else 0
        started = time.monotonic()
        calendar = make_calendar(root, start, end)
        pool = ThreadPoolExecutor(max_workers=converters, thread_name_prefix="qlib")
        # 中断时取消尚未开始的交易对，等待当前转换完成后再关闭下载池。
        stack.callback(pool.shutdown, cancel_futures=True)
        pending = {pool.submit(convert, symbol): symbol for symbol in symbols}
        for future in as_completed(pending):
            if args.cancel is not None and args.cancel.is_set():
                raise CancelledError()
            symbol = pending[future]
            try:
                result, reused = future.result()
            except CancelledError:
                raise
            except Exception as exc:
                # 单个交易对出错不影响其他下载，错误在报告和退出码中保留。
                result, reused = {"symbol": symbol, "status": "error", "error": str(exc)}, False
            status = ("已校验复用，" if reused else "") + describe(result)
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
            "start_utc": str(start), "end_utc": str(end), "selection": dataset.selection,
            "symbols": results, "cache": str(args.cache.resolve()),
        }
        code = save_report(root, report, show_paths=not previous)
        if resumable and code != 1:
            checkpoints.finish(root, symbols)
    success = sum(bool(r.get("rows")) for r in results)
    print(f"已写入 {success}/{len(symbols)} 个交易对")
    if resumable and code == 1:
        print(f"部分下载未完成，请用 --resume \"{root.resolve()}\" 重试")
    elif success and not previous:
        print(f"Qlib provider_uri = {root.resolve()}")
    return code
