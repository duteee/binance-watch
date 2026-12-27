"""从币安公开下载站使用的 S3 目录读取一分钟归档，不依赖当前成交额。"""

from calendar import monthrange
from concurrent.futures import as_completed
from datetime import date
from itertools import islice
import re
from urllib.parse import urlencode
from xml.etree import ElementTree

from public_data import MARKETS, check_symbol
from transfers import INDEX_HOST, get


BUCKET = f"https://{INDEX_HOST}/data.binance.vision"


def pages(prefix, pool, **options):
    params = {"list-type": 2, "prefix": prefix, **options}
    seen = set()
    while True:
        try:
            page = ElementTree.fromstring(get(f"{BUCKET}?{urlencode(params)}", pool))
        except ElementTree.ParseError as exc:
            raise ValueError(f"归档目录返回了无效的 XML，{prefix}") from exc
        truncated = page.findtext("{*}IsTruncated")
        if page.findtext("{*}Prefix") != prefix or truncated not in ("true", "false"):
            raise ValueError(f"归档目录响应异常，{prefix}")
        yield page
        if truncated == "false":
            return
        token = page.findtext("{*}NextContinuationToken")
        if not token or token in seen:
            raise ValueError(f"归档目录分页不完整，{prefix}")
        seen.add(token)
        params["continuation-token"] = token


def directory(market, cadence):
    return f"data/{MARKETS[market][0]}/{cadence}/klines/"


def futures_symbols(pool):
    symbols = set()
    for cadence in ("monthly", "daily"):
        prefix = directory("futures", cadence)
        for page in pages(prefix, pool, delimiter="/"):
            for entry in page.findall("{*}CommonPrefixes/{*}Prefix"):
                name = entry.text.removeprefix(prefix).removesuffix("/")
                if re.fullmatch(r"\w+USDT(?:_[0-9]{6})?", name):
                    symbols.add(check_symbol(name))
    if not symbols:
        raise ValueError("币安合约归档目录为空，请检查网络或代理")
    return symbols


def period_days(period):
    if len(period) == 10:
        day = date.fromisoformat(period)
        return day, day
    first = date.fromisoformat(period + "-01")
    return first, first.replace(day=monthrange(first.year, first.month)[1])


def files(market, symbol, cadence, pool, *, first_only=False):
    prefix = f"{directory(market, cadence)}{symbol}/1m/{symbol}-1m-"
    options = {"max-keys": 2} if first_only else {}
    pattern = r"\d{4}-\d{2}" if cadence == "monthly" else r"\d{4}-\d{2}-\d{2}"
    for page in pages(prefix, pool, **options):
        for entry in page.findall("{*}Contents"):
            key = entry.findtext("{*}Key", "")
            if key.startswith(prefix) and key.endswith(".zip"):
                period = key[len(prefix):-4]
                if re.fullmatch(pattern, period):
                    period_days(period)
                    yield period, int(entry.findtext("{*}Size"))


def inventory(market, symbol, inactive, pool):
    """在市品种只需确认首个日包。非在市品种按实际文件下载，避免逐日请求已失效的接口。"""
    monthly = dict(files(market, symbol, "monthly", pool))
    days = files(market, symbol, "daily", pool, first_only=not inactive)
    daily = dict(days if inactive else islice(days, 1))
    if not monthly and not daily:
        return {}
    first = period_days(min((*monthly, *daily)))[0]
    sizes = monthly.copy()
    info = {"first": str(first), "files": sizes}
    if inactive:
        sizes.update((p, size) for p, size in daily.items() if p[:7] not in monthly)
        last = max(period_days(p)[1] for p in sizes)
        if daily and max(daily)[:7] == last.strftime("%Y-%m"):
            last = date.fromisoformat(max(daily))
        info["inactive"] = True
        info["last"] = str(last)
    return info


def lookup(market, symbols, inactive, pool):
    if not symbols:
        return {}
    print(f"查询 {len(symbols)} 个交易对的历史归档范围…", flush=True)
    jobs = {pool.executor.submit(inventory, market, s, s in inactive, pool): s for s in symbols}
    result = {}
    for n, job in enumerate(as_completed(jobs), 1):
        if item := job.result():
            result[jobs[job]] = item
        if n % 50 == 0:
            print(f"已查询归档目录 {n}/{len(jobs)}", flush=True)
    return result


def available(info, start, end):
    return {period: None for period in sorted(info["files"])
            if period_days(period)[0] <= end and period_days(period)[1] >= start}
