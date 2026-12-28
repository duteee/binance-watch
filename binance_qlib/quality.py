"""按 UTC 分钟检查历史数据覆盖范围。没有上线时间证据时不推断上线日期。"""

import csv
from datetime import datetime, timezone
import io
import json
import os
from pathlib import Path
from tempfile import NamedTemporaryFile


LABELS = {
    "complete": "完整", "not_listed": "区间内尚未上线", "unverified": "边界待核实",
    "delivered": "区间前已交割", "gaps": "有缺口", "empty": "无数据", "error": "失败",
}


def trading_window(size, origin, onboard_ms, delivery_ms):
    """转换与检查共用的日历下标范围，包含上线所在分钟，截止到交割前。"""
    begin = max(0, min(size, onboard_ms // 60_000 - origin)) if onboard_ms is not None else 0
    stop = min(size, max(0, (delivery_ms + 59_999) // 60_000 - origin)) if delivery_ms else size
    return begin, stop


def coverage(symbol, calendar, present, origin, onboard_ms=None, archive_end=None, delivery_ms=None):
    """present 中的 1 表示这一分钟有真实记录，成交量为零也算有记录。"""
    size = len(calendar)
    count = present.count(1)
    first, last = present.find(1), present.rfind(1)
    known = onboard_ms is not None
    before, stop = trading_window(size, origin, onboard_ms, delivery_ms)
    if count and first < before:
        raise ValueError(f"数据早于目录中的上线时间，需核对 {symbol} 的历史记录")
    if delivery_ms and last >= stop:
        raise ValueError(f"发现交割后的数据，请按最新合约信息重建 {symbol}")
    after = size - stop
    unknown = 0 if known else (first if count else stop)
    # 归档终止只能说明最后可见的数据，不能用它推断精确退市时间。
    tail = 0
    if not delivery_ms and archive_end and count and calendar[-1][:10] >= archive_end:
        tail = size - last - 1
    stop -= tail
    expected = stop - before - unknown
    gaps = []
    cursor = before + unknown
    while (left := present.find(0, cursor, stop)) >= 0:
        right = present.find(1, left)
        if right < 0:
            right = stop
        kind = "internal"
        if not count:
            kind = "empty"
        elif left < first:
            kind = "leading"
        elif left > last:
            kind = "trailing"
        gaps.append({"kind": kind, "start_utc": calendar[left], "end_utc": calendar[right - 1],
                     "minutes": right - left})
        cursor = right

    if before == size:
        status = "not_listed"
    elif after == size:
        status = "delivered"
    elif not count:
        status = "empty"
    elif gaps:
        status = "gaps"
    elif unknown or tail:
        status = "unverified"
    else:
        status = "complete"
    result = {
        "symbol": symbol, "status": status, "rows": count, "expected_minutes": expected,
        "pre_listing_minutes": before, "unverified_minutes": unknown,
        "missing_minutes": expected - count, "window_absent_minutes": size - count,
        "gaps": gaps,
    }
    if known:
        result["onboard_ms"] = onboard_ms
        result["onboard_utc"] = datetime.fromtimestamp(onboard_ms / 1000, timezone.utc).isoformat()
    if delivery_ms:
        result.update(delivery_ms=delivery_ms, post_delivery_minutes=after,
                      delivery_utc=datetime.fromtimestamp(delivery_ms / 1000, timezone.utc).isoformat())
    elif archive_end:
        result.update(archive_end=archive_end, unverified_tail_minutes=tail)
    if count:
        result.update(first=calendar[first], last=calendar[last])
    return result


def describe(item):
    if "error" in item:
        return f"失败 {item['error']}"
    text = f"{LABELS[item['status']]}，{item['rows']} 条"
    for field, label in [("pre_listing_minutes", "上线前"), ("unverified_minutes", "起点待核实"),
                         ("post_delivery_minutes", "交割后"),
                         ("unverified_tail_minutes", "终点待核实"),
                         ("missing_minutes", "缺口")]:
        if item.get(field):
            text += f"，{label} {item[field]} 分钟"
    if item.get("skipped_pre_listing_rows"):
        text += f"，已过滤上线前记录 {item['skipped_pre_listing_rows']} 条"
    return text


def atomic_write(path: Path, content: bytes):
    tmp = NamedTemporaryFile(dir=path.parent, delete=False)
    name = Path(tmp.name)
    try:
        with tmp:
            tmp.write(content)
        os.replace(name, path)
    finally:
        name.unlink(missing_ok=True)


def save_report(root: Path, report, filename="report.json", *, show_paths=True):
    results = report["symbols"]
    summary = {status: 0 for status in LABELS}
    csv_file = io.StringIO(newline="")
    writer = csv.writer(csv_file)
    writer.writerow(["symbol", "kind", "start_utc", "end_utc", "minutes",
                     "found_at_source", "absent_at_source", "source_error"])
    for item in results:
        summary[item["status"]] += 1
        for gap in item.get("gaps", []):
            writer.writerow([item["symbol"], gap["kind"], gap["start_utc"], gap["end_utc"], gap["minutes"],
                             gap.get("found_at_source"), gap.get("absent_at_source"), gap.get("source_error")])
    report["summary"] = summary
    atomic_write(root / "gaps.csv", csv_file.getvalue().encode("utf-8-sig"))
    atomic_write(root / filename, (json.dumps(report, ensure_ascii=False, indent=2) + "\n").encode())
    print(" | ".join(f"{LABELS[k]} {v}" for k, v in summary.items() if v))
    if show_paths:
        print(f"质量报告 {root / filename}，缺口明细 {root / 'gaps.csv'}")
    if summary["empty"] or summary["error"]:
        return 1
    return 2 if summary["gaps"] or summary["unverified"] else 0
