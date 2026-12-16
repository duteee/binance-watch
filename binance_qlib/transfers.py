"""公开文件下载线程池。每个线程复用自己的归档连接，限流等待按主机共享。"""

from concurrent.futures import ThreadPoolExecutor
from contextlib import nullcontext
from http.client import HTTPException, HTTPSConnection
import os
import ssl
from threading import Lock, local
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import BaseHandler, ProxyHandler, build_opener, getproxies, urlopen


ARCHIVE_HOST = "data.binance.vision"
PROXY_ENV = "BT_MARKET_PROXY"


def normalize_proxy(value):
    """只允许不含账号密码的 HTTP 代理，避免凭据进入本地设置和任务日志。"""
    value = value.strip()
    if not value:
        return ""
    try:
        parts = urlsplit(value if "://" in value else "http://" + value)
        if (parts.scheme == "http" and parts.hostname and parts.port and parts.username is None
                and parts.path in ("", "/") and not any(ch in value for ch in "?#\\%")
                and all(32 < ord(ch) < 127 for ch in value)):
            return "http://" + parts.netloc
    except ValueError:
        pass
    raise ValueError("代理地址应为 http://主机:端口，不含账号、密码或路径")


def add_proxy_option(parser):
    parser.add_argument("--proxy", help=f"公开数据 HTTP 代理，例如 http://127.0.0.1:7890，默认读取 {PROXY_ENV}")


def transfer_pool(args):
    if args.offline:
        return nullcontext(None)
    proxy = (args.proxy or "").strip() or os.getenv(PROXY_ENV, "").strip()
    pool = DownloadPool(args.workers, proxy)
    if proxy:
        print("公开数据使用指定的 HTTP 代理", flush=True)
    return pool


class _Tunnel(BaseHandler):
    """为每个 HTTPS 请求设置 CONNECT，包括重定向。显式配置不受系统 NO_PROXY 影响。"""

    def __init__(self, address):
        self.address = address

    def https_request(self, request):
        request.set_proxy(self.address, "http")
        return request

    def http_request(self, request):
        raise ValueError("拒绝将公开数据请求重定向到非 HTTPS 地址")

    ftp_open = http_request


class DownloadPool:
    def __init__(self, workers, proxy=""):
        self._proxy = urlsplit(normalize_proxy(proxy))
        self.executor = ThreadPoolExecutor(max_workers=workers, thread_name_prefix="archive")
        self._thread = local()
        self._lock = Lock()
        self._connections = []
        self._resume_at = {}
        self._reuse = bool(self._proxy.netloc) or not getproxies().get("https")
        self._tls = ssl.create_default_context()
        self.received = 0

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.executor.shutdown(wait=True, cancel_futures=True)
        for connection in self._connections:
            connection.close()

    def wait_for_host(self, host):
        while True:
            with self._lock:
                delay = self._resume_at.get(host, 0) - time.monotonic()
            if delay <= 0:
                return
            time.sleep(delay)

    def pause_host(self, host, delay):
        with self._lock:
            self._resume_at[host] = max(self._resume_at.get(host, 0), time.monotonic() + delay)

    def _read_url(self, url):
        if not self._proxy.netloc:
            return read_url(url)
        opener = getattr(self._thread, "opener", None)
        if opener is None:
            opener = build_opener(ProxyHandler({}), _Tunnel(self._proxy.netloc))
            self._thread.opener = opener
        with opener.open(url, timeout=30) as response:
            return response.read()

    def read(self, url):
        parts = urlsplit(url)
        self.wait_for_host(parts.netloc)
        if self._reuse and parts.scheme == "https" and parts.netloc == ARCHIVE_HOST:
            connection = getattr(self._thread, "connection", None)
            if connection is None:
                if self._proxy.netloc:
                    connection = HTTPSConnection(self._proxy.hostname, self._proxy.port, timeout=30, context=self._tls)
                    connection.set_tunnel(ARCHIVE_HOST, 443)
                else:
                    connection = HTTPSConnection(ARCHIVE_HOST, timeout=30, context=self._tls)
                self._thread.connection = connection
                with self._lock:
                    self._connections.append(connection)
            try:
                target = parts.path + ("?" + parts.query if parts.query else "")
                connection.request("GET", target)
                with connection.getresponse() as response:
                    data = response.read()
            except (OSError, HTTPException):
                connection.close()
                raise
            if response.status >= 400:
                raise HTTPError(url, response.status, response.reason, response.headers, None)
            if 300 <= response.status < 400:
                data = self._read_url(url)
        else:
            data = self._read_url(url)
        with self._lock:
            self.received += len(data)
        return data


def read_url(url):
    with urlopen(url, timeout=30) as response:
        return response.read()


def get(url: str, pool: DownloadPool | None = None) -> bytes:
    for attempt in range(4):
        delay = 2**attempt
        try:
            return pool.read(url) if pool else read_url(url)
        except HTTPError as exc:
            retry = (exc.headers or {}).get("Retry-After", "")
            if retry.isdigit():
                delay = max(delay, int(retry))
            if pool and exc.code in (429, 503):
                pool.pause_host(urlsplit(url).netloc, delay)
            if attempt == 3 or (exc.code != 429 and exc.code < 500):
                raise
        except (OSError, HTTPException):
            if attempt == 3:
                raise
        time.sleep(delay)
