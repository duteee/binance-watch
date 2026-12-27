"""仅使用币安公开的市场数据，无需账户或 API 密钥。"""

from calendar import monthrange
import csv
from datetime import date, datetime, timedelta, timezone
import hashlib
import io
from itertools import groupby, islice
import json
import math
from pathlib import Path
import re
from urllib.error import HTTPError
from urllib.parse import quote, urlencode
from zipfile import ZipFile

from qlib_bin import day_start, minute_of, MINUTES_PER_DAY
from quality import atomic_write
from transfers import ARCHIVE_HOST, DownloadPool, get


ARCHIVES = f"https://{ARCHIVE_HOST}/data"
MARKETS = {
    "spot": ("spot", "https://data-api.binance.vision/api/v3"),
    "futures": ("futures/um", "https://fapi.binance.com/fapi/v1"),
}
EXCLUDED = {"USDT", "USDC", "FDUSD", "TUSD", "DAI", "EUR", "GBP", "BUSD", "USDP"}
LEVERAGED = ("UP", "DOWN", "BULL", "BEAR")


def check_symbol(symbol: str) -> str:
    # 币安也有非 ASCII 名称。只允许字母、数字、下划线，避免将路径传入缓存。
    symbol = symbol.strip().upper()
    if not re.fullmatch(r"\w+USDT(?:_[0-9]{6})?", symbol):
        raise ValueError(f"无效的 USDT 交易对 {symbol!r}")
    return symbol


def exchange_info(market, *, pool=None):
    api = MARKETS[market][1]
    query = "?permissions=SPOT&showPermissionSets=false" if market == "spot" else ""
    return json.loads(get(api + "/exchangeInfo" + query, pool))["symbols"]


def listing_times(pairs):
    return {pair["symbol"]: int(pair["onboardDate"]) for pair in pairs
            if pair.get("onboardDate") and int(pair["onboardDate"]) > 0}


def cached_listings(cache, market):
    path = cache / market / "onboard.json"
    return json.loads(path.read_text(encoding="utf-8")) if path.is_file() else {}


def settlements(pairs, *, inactive, listings, cached):
    """退市后的归档可能仍含固定价格的占位 K 线，仅以已发生的官方交割时间为界。"""
    result = {}
    now = datetime.now(timezone.utc).timestamp() * 1000

    def remember(symbol, ms):
        if symbol in inactive and listings.get(symbol, 0) < ms <= now:
            last = datetime.fromtimestamp((ms - 1) / 1000, timezone.utc).date()
            result[symbol] = {"last": str(last), "delivery_ms": ms}

    # 旧合约可能从交易所名录移除。归档末日无法替代已确认的交割分钟。
    for symbol in inactive:
        remember(symbol, int(cached.get(symbol, {}).get("delivery_ms") or 0))
    for pair in pairs:
        if pair["status"] in ("SETTLING", "SETTLED", "DELIVERED", "CLOSE"):
            remember(pair["symbol"], int(pair.get("deliveryDate") or 0))
    return result


def cached_ends(cache, market):
    path = cache / market / "ends.json"
    return json.loads(path.read_text(encoding="utf-8")) if path.is_file() else {}


def discover(market: str, minimum: float, maximum: float, pairs=None, *, pool=None) -> list[str]:
    """与工程默认的小盘口径一致，保留全部符合条件的交易对。"""
    api = MARKETS[market][1]
    if pairs is None:
        pairs = exchange_info(market, pool=pool)
    query = "?type=MINI" if market == "spot" else ""
    tickers = json.loads(get(api + "/ticker/24hr" + query, pool))
    volumes = {t["symbol"]: float(t["quoteVolume"]) for t in tickers}
    symbols = set()
    for pair in pairs:
        if pair["status"] != "TRADING" or pair["quoteAsset"] != "USDT":
            continue
        base = pair["baseAsset"].upper()
        if base in EXCLUDED or any(base.endswith(s) and len(base) > len(s) for s in LEVERAGED):
            continue
        volume = volumes.get(pair["symbol"])
        if volume is None or not math.isfinite(volume):
            continue
        if volume >= minimum and (not maximum or volume <= maximum):
            symbols.add(check_symbol(pair["symbol"]))
    return sorted(symbols)


def read_verified(path: Path) -> bytes | None:
    checksum = path.with_suffix(path.suffix + ".CHECKSUM")
    if not path.is_file() or not checksum.is_file():
        return None
    data = path.read_bytes()
    if checksum.read_bytes().split()[:1] == [hashlib.sha256(data).hexdigest().encode()]:
        return data
    return None


def save_cache(path: Path, data: bytes):
    path.parent.mkdir(parents=True, exist_ok=True)
    atomic_write(path, data)
    atomic_write(path.with_suffix(path.suffix + ".CHECKSUM"), hashlib.sha256(data).hexdigest().encode())


def archive(cache: Path, market: str, symbol: str, period: str, *, pool=None) -> bytes | None:
    """先核对缓存。只把明确的 404 当成缺包，不吞掉网络错误和校验失败。"""
    cadence = "monthly" if len(period) == 7 else "daily"
    name = f"{symbol}-1m-{period}.zip"
    path = cache / market / symbol / name
    data = read_verified(path)
    if data is not None:
        return data

    prefix = MARKETS[market][0]
    url = f"{ARCHIVES}/{prefix}/{cadence}/klines/{quote(symbol)}/1m/{quote(name)}"
    try:
        data = get(url, pool)
    except HTTPError as exc:
        if exc.code == 404:
            return None
        raise
    expected = get(url + ".CHECKSUM", pool).split()[0].decode("ascii").lower()
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError(f"SHA-256 校验失败 {name}")
    save_cache(path, data)
    return data


def csv_rows(data: bytes):
    with ZipFile(io.BytesIO(data)) as z:
        (name,) = [n for n in z.namelist() if n.lower().endswith(".csv")]
        with z.open(name) as raw, io.TextIOWrapper(raw, encoding="utf-8-sig", newline="") as f:
            for row in csv.reader(f):
                if row and row[0].lower() not in {"open_time", "open time"}:
                    yield row


def public_day(market: str, symbol: str, day: date, *, pool=None):
    """日包尚未发布时，仅请求完整 UTC 日内的公开历史 K 线。"""
    start = day_start(day)
    yield from public_minutes(market, symbol, start, start + MINUTES_PER_DAY, pool=pool)


def public_minutes(market, symbol, start, stop, *, pool=None):
    """读取左闭右开的 UTC 分钟区间，检查缺口时只查询缺失的时间段。"""
    api = MARKETS[market][1]
    while start < stop:
        limit = min(1000, stop - start)
        params = urlencode(dict(symbol=symbol, interval="1m", startTime=start * 60_000,
                                endTime=stop * 60_000 - 1, limit=limit))
        rows = json.loads(get(f"{api}/klines?{params}", pool))
        if not rows:
            break
        for row in rows:
            minute = minute_of(row)
            if not start <= minute < stop:
                raise ValueError(f"公开接口返回了越界或乱序时间 {row[0]}")
            yield row
            start = minute + 1
        if len(rows) < limit:
            break


def archive_plan(start: date, end: date, today: date):
    """计划中的月包附带 404 时需改取的日包，只包含用户指定的日期。"""
    days = (start + timedelta(days=i) for i in range((end - start).days + 1))
    plan = {}
    for month, group in groupby(days, key=lambda d: d.strftime("%Y-%m")):
        dates = [day.isoformat() for day in group]
        if len(dates) > 1 and month < today.strftime("%Y-%m"):
            plan[month] = dates
        else:
            plan.update(dict.fromkeys(dates))
    return plan


def history(cache: Path, market: str, symbol: str, plan, downloads: DownloadPool, *, indexed=False):
    """文件线程只负责下载、校验和缓存。按日期在调用线程解压、转换。"""
    def fetch(period):
        downloads.check_cancelled()
        data = archive(cache, market, symbol, period, pool=downloads)
        if data is not None:
            return csv_rows(data)  # 生成器在消费时才解压
        if indexed:
            raise ValueError(f"目录中列出的归档不存在 {symbol} {period}")
        if len(period) == 7:
            return None
        path = cache / market / symbol / f"{symbol}-1m-{period}.rest.json"
        cached = read_verified(path)
        if cached is not None:
            rows = json.loads(cached)
            if len(rows) == MINUTES_PER_DAY:
                return rows
        rows = list(public_day(market, symbol, date.fromisoformat(period), pool=downloads))
        if rows:
            save_cache(path, json.dumps(rows, separators=(",", ":")).encode())
        return rows

    # 只预取有限个压缩包，避免多年任务把所有已完成的 ZIP 堆在内存里。
    def batches(periods):
        pending = iter(periods)
        while batch := list(islice(pending, min(downloads.workers, 8))):
            for period, rows in zip(batch, downloads.executor.map(fetch, batch)):
                downloads.check_cancelled()
                if rows is None:
                    yield from batches(plan[period])
                else:
                    yield from rows
    yield from batches(plan)


def cached_files(cache: Path, market: str, symbols=None):
    """按缓存文件名索引可用区间。相同月份优先使用官方月包，日包优先于补取记录。"""
    root = cache / market
    selected = set(symbols or [])
    files = {}
    for path in root.glob("*/*-1m-*"):
        symbol = path.parent.name
        if selected and symbol not in selected:
            continue
        match = re.fullmatch(r"(\w+)-1m-(\d{4}-\d{2}(?:-\d{2})?)\.(zip|rest\.json)", path.name)
        if not match or match[1] != symbol:
            continue
        periods = files.setdefault(check_symbol(symbol), {})
        period = match[2]
        if path.suffix == ".zip" or period not in periods:
            periods[period] = path

    if selected - files.keys():
        raise ValueError(f"找不到指定交易对的缓存 {sorted(selected - files.keys())}")
    if not files:
        raise ValueError(f"未在 {root} 找到 1m 缓存，请将 --cache 指向市场目录的上一级")
    result = {}
    for symbol, periods in files.items():
        result[symbol] = []
        for period, path in sorted(periods.items()):
            if len(period) == 7:
                start = date.fromisoformat(period + "-01")
                end = start.replace(day=monthrange(start.year, start.month)[1])
            elif period[:7] in periods:
                continue
            else:
                start = end = date.fromisoformat(period)
            result[symbol].append((start, end, path))
    return result


def cached_rows(files):
    """只读本地已校验的文件。损坏或缺少校验文件时不联网回退。"""
    for path in files:
        data = read_verified(path)
        if data is None:
            raise ValueError(f"缓存缺失或 SHA-256 校验失败 {path}")
        if path.suffix == ".zip":
            yield from csv_rows(data)
        else:
            yield from json.loads(data)
