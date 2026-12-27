"""检查或按日追加已有 Qlib 目录，仅处理已结束的 UTC 日。"""

import argparse
from concurrent.futures import CancelledError
from datetime import date, datetime, timedelta, timezone
import json
from itertools import zip_longest
from pathlib import Path
import shutil
import sys
from tempfile import mkdtemp
import time

import archive_index
from checkpoints import MANIFEST
from dataset_builder import build_dataset
from dataset_files import publish, writer
from planning import DatasetPlan
from public_data import (MARKETS, cached_ends, cached_listings, check_symbol, exchange_info, listing_times,
                         public_minutes, settlements)
from qlib_bin import blank_columns, calendar_minutes, day_start, read_columns
from quality import atomic_write, coverage, describe, save_report
from transfers import add_network_options, transfer_pool


HERE = Path(__file__).resolve().parent
BEIJING = timezone(timedelta(hours=8))


def read_dataset(root):
    if (root / MANIFEST).exists():
        raise ValueError("下载未完成，请先继续下载此目录")
    report = json.loads((root / "report.json").read_text(encoding="utf-8"))
    if report["market"] not in MARKETS or report["frequency"] != "1min":
        raise ValueError("仅支持本工具生成的 1min 数据集")
    start = date.fromisoformat(report["start_utc"])
    end = date.fromisoformat(report["end_utc"])
    if start > end or start.year < 2017 or end >= datetime.now(timezone.utc).date():
        raise ValueError("报告中的日期范围无效")
    symbols = [item["symbol"] for item in report["symbols"]]
    if not symbols or len(set(symbols)) != len(symbols) or any(check_symbol(s) != s for s in symbols):
        raise ValueError("报告中的交易对为空、重复或不合法")
    calendar = calendar_minutes(start, end)
    with (root / "calendars/1min.txt").open(encoding="ascii") as f:
        if any(a != b for a, b in zip_longest((line.rstrip("\n") for line in f), calendar)):
            raise ValueError("1min 日历与报告区间不一致，可能缺少或重复时间戳")
    expected = [f"{s['symbol']}\t{s['first']}\t{s['last']}" for s in report["symbols"] if s.get("rows")]
    if (root / "instruments/all.txt").read_text(encoding="utf-8").splitlines() != expected:
        raise ValueError("交易对清单与报告不一致")
    return report, calendar


def check_source(market, result, downloads):
    """只核对时间戳，不用其他价格填充缺口。"""
    for gap in result["gaps"]:
        start = datetime.fromisoformat(gap["start_utc"]).replace(tzinfo=timezone.utc)
        first = int(start.timestamp()) // 60
        try:
            rows = public_minutes(market, result["symbol"], first, first + gap["minutes"], pool=downloads)
            found = sum(1 for _ in rows)
            gap.update(found_at_source=found, absent_at_source=gap["minutes"] - found)
        except Exception as exc:
            gap["source_error"] = str(exc)
            # 该交易对的接口异常时，未核对区间保持空白。
            break


def audit(root, report, calendar, listings, verify_gaps=False, staging=False, cancel=None, downloads=None):
    origin = day_start(date.fromisoformat(report["start_utc"]))
    results = []
    total = len(report["symbols"])
    for index, item in enumerate(report["symbols"], 1):
        if cancel is not None and cancel.is_set():
            raise CancelledError()
        symbol = item["symbol"]
        try:
            if "error" in item:
                raise ValueError(item["error"])
            if item["rows"]:
                present, _ = read_columns(root, item, calendar, len(calendar), blank_columns(len(calendar)))
            else:
                present = bytearray(len(calendar))
            result = coverage(symbol, calendar, present, origin, listings.get(symbol), item.get("archive_end"),
                              item.get("delivery_ms"))
            result["hash_verified"] = bool(item.get("sha256"))
            if verify_gaps:
                check_source(report["market"], result, downloads)
        except (ValueError, KeyError, OSError, OverflowError) as exc:
            result = {"symbol": symbol, "status": "error", "error": str(exc)}
        if not staging and (result["status"] != "complete" or result.get("pre_listing_minutes")
                            or index % 25 == 0 or index == total):
            print(f"[{index}/{total}] {symbol} {describe(result)}", flush=True)
        results.append(result)
    if verify_gaps:
        gaps = [gap for item in results for gap in item.get("gaps", [])]
        found = sum(g.get("found_at_source", 0) for g in gaps)
        absent = sum(g.get("absent_at_source", 0) for g in gaps)
        unchecked = sum(g["minutes"] for g in gaps) - found - absent
        print(f"缺口复核 | 接口有记录 {found} 分钟 | 接口也无记录 {absent} 分钟 | 未核实 {unchecked} 分钟")
    return save_report(root, {**report, "symbols": results,
                              "checked_utc": datetime.now(timezone.utc).isoformat()}, "audit.json",
                       show_paths=not staging)


def update(args, root, report, listings, now, end, downloads, inactive, settled):
    start = date.fromisoformat(report["start_utc"])
    last = date.fromisoformat(report["end_utc"])
    symbols = [s["symbol"] for s in report["symbols"]]
    print(f"追加 UTC {last + timedelta(days=1)} 至 {end}，沿用原名单 {len(symbols)} 个交易对")
    catalog = {s: settled[s] for s in inactive & settled.keys()}
    for item in report["symbols"]:
        symbol = item["symbol"]
        if symbol not in inactive or symbol in catalog:
            continue
        if not item.get("delivery_ms") and item.get("archive_end") and item["archive_end"] <= str(last):
            catalog[symbol] = dict(inactive=True, first=str(start), last=item["archive_end"], files={})
    refresh = inactive - catalog.keys()
    catalog.update(archive_index.lookup(args.market, sorted(refresh), inactive, downloads))
    if missing := inactive - catalog.keys():
        raise ValueError(f"无法确认非在市合约的归档范围，原数据保留 {sorted(missing)}")
    work = Path(mkdtemp(prefix=".qlib-update-", dir=root))
    stage, backup = work / "new", work / "backup"
    committed = False
    try:
        plan = DatasetPlan(start, end, symbols, report["selection"], listings, catalog)
        code = build_dataset(args, stage, now, plan, downloads, previous=(root, report))
        latest, calendar = read_dataset(stage)
        if code != 1:
            code = audit(stage, latest, calendar, listings, staging=True, cancel=args.cancel)
        # 旧区间已有的缺口仍列入报告，新增区间缺失时保留上次成功数据。
        cutoff = f"{last} 23:59:00"
        incomplete = [s["symbol"] for s in latest["symbols"]
                      if any(g["end_utc"] > cutoff for g in s.get("gaps", []))
                      or (s.get("unverified_minutes") and s.get("first", "") > cutoff)]
        if code == 1 or incomplete:
            diagnostic = stage / "audit.json" if (stage / "audit.json").exists() else stage / "report.json"
            atomic_write(root / "last_failed_update.json", diagnostic.read_bytes())
            print(f"更新未发布，原数据保留。详情见 {root / 'last_failed_update.json'}")
            return code or 2
        if args.cancel is not None and args.cancel.is_set():
            raise CancelledError()
        publish(root, stage, backup)
        committed = True
        print(f"更新完成，Qlib 目录 {root}，最新 UTC 日 {end}")
        return code
    finally:
        if (committed or not backup.exists()) and work.resolve().parent == root and work.name.startswith(".qlib-update-"):
            shutil.rmtree(work)
        else:
            print(f"更新回滚异常，已保留备份 {backup}", file=sys.stderr)


def run(args, now):
    root = args.output.resolve()
    report, calendar = read_dataset(root)
    args.market = report["market"]
    end = args.end or now.date() - timedelta(days=1)
    if end >= now.date():
        raise ValueError("--end 必须是已结束的 UTC 日")
    if args.update and end <= date.fromisoformat(report["end_utc"]):
        print(f"数据已覆盖至 {report['end_utc']} UTC，无需追加")
        return 0
    if args.dry_run:
        print(f"{root} | {args.market} | 已有 {report['start_utc']} 至 {report['end_utc']} UTC")
        if args.update:
            print(f"拟更新至 {end} UTC，沿用 {len(report['symbols'])} 个交易对")
        return 0

    listings = cached_listings(args.cache, args.market)
    listings.update({s["symbol"]: s["onboard_ms"] for s in report["symbols"] if s.get("onboard_ms")})
    with transfer_pool(args) as downloads:
        inactive = set()
        settled = {}
        if args.market == "futures" and not args.offline:
            pairs = exchange_info(args.market, pool=downloads)
            listings.update(listing_times(pairs))
            active = {p["symbol"] for p in pairs if p["status"] == "TRADING"}
            inactive = {s["symbol"] for s in report["symbols"]} - active
            cached = cached_ends(args.cache, args.market)
            for item in report["symbols"]:
                if item.get("delivery_ms") and not cached.get(item["symbol"], {}).get("delivery_ms"):
                    cached[item["symbol"]] = {"delivery_ms": item["delivery_ms"]}
            settled = settlements(pairs, inactive=inactive, listings=listings, cached=cached)
            for item in report["symbols"]:
                if item["symbol"] in settled:
                    item["delivery_ms"] = settled[item["symbol"]]["delivery_ms"]
        if not args.update:
            return audit(root, report, calendar, listings, args.verify_gaps, cancel=args.cancel, downloads=downloads)
        return update(args, root, report, listings, now, end, downloads, inactive, settled)


def once(args, now):
    if args.dry_run:
        return run(args, now)
    with writer(args.output):
        return run(args, now)


def next_run(now, at):
    local = now.astimezone(BEIJING)
    due = datetime.combine(local.date(), at, tzinfo=BEIJING)
    return due if due >= local else due + timedelta(days=1)


def main(argv=None, *, cancel=None):
    parser = argparse.ArgumentParser(description=__doc__)
    add_network_options(parser)
    parser.add_argument("--output", type=Path, required=True, help="已有 Qlib 目录，必须包含 report.json")
    parser.add_argument("--cache", type=Path, default=HERE / "cache", help="原始行情缓存根目录")
    parser.add_argument("--workers", type=int, default=16)
    parser.add_argument("--update", action="store_true", help="追加新数据，默认只检查")
    parser.add_argument("--offline", action="store_true", help="检查时不刷新公开上线时间")
    parser.add_argument("--verify-gaps", action="store_true", help="向公开历史接口逐段复查已定位的缺口")
    parser.add_argument("--end", type=date.fromisoformat, help="单次更新的截止 UTC 日期")
    parser.add_argument("--daily-at", type=lambda s: datetime.strptime(s, "%H:%M").time(),
                        help="按北京时间 HH:MM 每日运行，需保持进程开启")
    parser.add_argument("--dry-run", action="store_true", help="预览，不联网、不写文件")
    args = parser.parse_args(argv)
    args.cancel = cancel
    if not 1 <= args.workers <= 32:
        parser.error("--workers 应为 1 到 32")
    if args.update and args.offline:
        parser.error("离线模式只用于检查已有数据")
    if args.verify_gaps and (args.update or args.offline):
        parser.error("--verify-gaps 只适用于联网检查")
    if args.end and (not args.update or args.daily_at):
        parser.error("--end 仅用于单次追加")
    if not args.daily_at:
        return once(args, datetime.now(timezone.utc))
    if not (args.output / "report.json").is_file():
        parser.error("请先指定已下载完成、含 report.json 的目录")
    while True:
        due = next_run(datetime.now(timezone.utc), args.daily_at)
        print(f"下次运行时间 {due.isoformat()}（北京时间）", flush=True)
        if args.dry_run:
            return once(args, due.astimezone(timezone.utc))
        while (wait := due.timestamp() - time.time()) > 0:
            time.sleep(min(wait, 60))
        try:
            code = once(args, datetime.now(timezone.utc))
            print(f"本次运行退出码 {code}", flush=True)
        except Exception as exc:
            print(f"维护失败 {exc}", file=sys.stderr, flush=True)


if __name__ == "__main__":
    if sys.platform == "win32":
        sys.stdout.reconfigure(encoding="utf-8")
        sys.stderr.reconfigure(encoding="utf-8")
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit("维护已停止")
    except (OSError, ValueError, KeyError, OverflowError) as exc:
        sys.exit(f"维护失败 {exc}")
