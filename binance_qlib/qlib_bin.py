"""把公开的 1m K 线按 UTC 对齐，写入 Qlib 的本地 FileStorage。"""

from array import array
from datetime import date, timedelta
import hashlib
import math
from pathlib import Path
import sys
from tempfile import NamedTemporaryFile

from quality import atomic_write, coverage, trading_window


FIELDS = ("open", "high", "low", "close", "volume", "amount", "vwap")
MINUTES_PER_DAY = 1440


def minute_of(row):
    """现货自 2025 年起使用微秒，早期现货、合约和 REST 默认使用毫秒。"""
    timestamp = int(row[0])
    unit = 60_000_000 if timestamp >= 10**15 else 60_000
    minute, remainder = divmod(timestamp, unit)
    if remainder:
        raise ValueError(f"K 线开盘时间未对齐分钟 {timestamp}")
    return minute


def day_start(day: date) -> int:
    return (day - date(1970, 1, 1)).days * MINUTES_PER_DAY


class MinuteCalendar:
    """支持按分钟访问和逐日输出，无需为每分钟长期保存一个字符串。"""

    clocks = tuple(f"{m // 60:02}:{m % 60:02}:00" for m in range(MINUTES_PER_DAY))

    def __init__(self, start, end):
        self.start = start
        self.days = (end - start).days + 1

    def __len__(self):
        return self.days * MINUTES_PER_DAY

    def __getitem__(self, index):
        if index < 0:
            index += len(self)
        if not 0 <= index < len(self):
            raise IndexError(index)
        day, minute = divmod(index, MINUTES_PER_DAY)
        return f"{self.start + timedelta(days=day)} {self.clocks[minute]}"

    def __iter__(self):
        for day in range(self.days):
            prefix = str(self.start + timedelta(days=day)) + " "
            for clock in self.clocks:
                yield prefix + clock


def calendar_minutes(start: date, end: date):
    return MinuteCalendar(start, end)


def make_calendar(root: Path, start: date, end: date):
    calendar = calendar_minutes(start, end)
    (root / "calendars").mkdir(exist_ok=True)
    target = root / "calendars" / "1min.txt"
    tmp = NamedTemporaryFile("w", dir=target.parent, encoding="ascii", newline="\n", delete=False)
    try:
        with tmp:
            tmp.writelines(stamp + "\n" for stamp in calendar)
        Path(tmp.name).replace(target)
    finally:
        Path(tmp.name).unlink(missing_ok=True)
    return calendar


def read_columns(root, item, calendar, old_size, columns):
    """校验磁盘中的偏移、长度、时间、散列和空值分布，可复用旧列进行增量更新。"""
    folder = root / "features" / item["symbol"].lower()
    present = bytearray(len(calendar))
    first = last = None
    digests = {}
    for field, column in zip(FIELDS, columns):
        raw = (folder / f"{field}.1min.bin").read_bytes()
        digests[field] = hashlib.sha256(raw).hexdigest()
        if item.get("sha256") and digests[field] != item["sha256"][field]:
            raise ValueError(f"{field} 文件 SHA-256 不匹配")
        values = array("f")
        values.frombytes(raw)
        if sys.byteorder == "big":
            values.byteswap()
        if len(values) < 2 or not values[0].is_integer() or values[0] < 0:
            raise ValueError(f"{field} 文件头无效")
        offset = int(values[0])
        stop = offset + len(values) - 1
        if stop > old_size:
            raise ValueError(f"{field} 超出原日历")
        if first is None:
            first, last = offset, stop - 1
            if calendar[first] != item["first"] or calendar[last] != item["last"]:
                raise ValueError("文件起止时间与报告不符")
        elif (offset, stop - 1) != (first, last):
            raise ValueError(f"{field} 长度或偏移不一致")
        column[offset:stop] = values[1:]
        if field == "open":
            present[offset:stop] = bytearray(not math.isnan(v) for v in values[1:])
            if not present[first] or not present[last] or present.count(1) != item["rows"]:
                raise ValueError("有效行数或起止值与报告不符")
        if not item.get("sha256"):  # 老版本输出没有散列，逐字段核对记录掩码。
            for i in range(offset, stop):
                expected = present[i] and (field != "vwap" or columns[4][i] > 0)
                if (expected and not (math.isfinite(column[i]) and column[i] >= 0)) or (
                    not expected and not math.isnan(column[i])
                ):
                    raise ValueError(f"{field} 数据异常 {calendar[i]}")
    return present, digests


def blank_columns(size):
    return [array("f", [math.nan]) * size for _ in FIELDS]


def write_symbol(root: Path, symbol: str, rows, start: date, calendar,
                 onboard_ms=None, previous=None, archive_end=None, delivery_ms=None):
    """每次仅保留一个交易对的列，按绝对分钟定位，缺口不做前向填充。"""
    origin = day_start(start)
    size = len(calendar)
    begin, stop = trading_window(size, origin, onboard_ms, delivery_ms)
    columns = blank_columns(size)
    present = bytearray(size)
    skipped = 0
    if previous:
        old_root, item, old_size = previous
        present, _ = read_columns(old_root, item, calendar, old_size, columns)
        skipped = item.get("skipped_pre_listing_rows", 0)
    for row in rows:
        index = minute_of(row) - origin
        if not 0 <= index < stop:  # 月包可能超出所需区间，交割后可能仍有占位记录
            continue
        if previous and index < old_size:
            continue
        # 整月归档可能含旧合约的占位行情，上线当天也可能有提前成交的分钟。
        if index < begin:
            skipped += 1
            continue
        if present[index]:
            raise ValueError(f"重复的 K 线 {calendar[index]}")
        # 币安第 7 列为收盘时间，成交额在第 8 列。
        raw = tuple(float(row[i]) for i in (1, 2, 3, 4, 5, 7))
        if not all(math.isfinite(v) and v >= 0 for v in raw):
            raise ValueError(f"无效的价格或成交量 {calendar[index]}")
        opening, high, low, close = raw[:4]
        if not (low <= opening <= high and low <= close <= high):
            raise ValueError(f"开高低收关系异常 {calendar[index]}")
        volume, amount = raw[-2:]
        values = (*raw, amount / volume if volume else math.nan)
        for column, value in zip(columns, values):
            column[index] = value
        present[index] = 1

    result = coverage(symbol, calendar, present, origin, onboard_ms, archive_end, delivery_ms)
    if skipped:
        result["skipped_pre_listing_rows"] = skipped
    if not result["rows"]:
        return result
    first, last = present.find(1), present.rfind(1)
    folder = root / "features" / symbol.lower()
    folder.mkdir(parents=True, exist_ok=True)
    result["sha256"] = {}
    for field, column in zip(FIELDS, columns):
        # Qlib 的首个 float32 是首条记录在共享日历中的下标。
        data = array("f", [first])
        data.extend(column[first : last + 1])
        if data.itemsize != 4:
            raise RuntimeError("当前平台不支持 4 字节 float")
        if sys.byteorder == "big":
            data.byteswap()
        raw = data.tobytes()
        atomic_write(folder / f"{field}.1min.bin", raw)
        result["sha256"][field] = hashlib.sha256(raw).hexdigest()
    return result


def write_instruments(root: Path, results):
    (root / "instruments").mkdir(exist_ok=True)
    lines = (f"{item['symbol']}\t{item['first']}\t{item['last']}\n" for item in results if item.get("rows"))
    atomic_write(root / "instruments" / "all.txt", "".join(lines).encode())
