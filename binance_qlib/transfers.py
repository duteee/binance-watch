"""公开文件下载线程池。每个线程复用自己的归档连接，限流等待按主机共享。"""

from concurrent.futures import CancelledError, ThreadPoolExecutor
from contextlib import nullcontext
from http.client import HTTPException, HTTPSConnection
import ssl
from threading import Lock, local
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import HTTPSHandler, ProxyHandler, build_opener, getproxies

from data_proxy import DataHTTPSHandler, SecureRedirect, resolve_proxy
from data_tls import certificate_error, create_tls_context


ARCHIVE_HOST = "data.binance.vision"
INDEX_HOST = "s3-ap-northeast-1.amazonaws.com"


def add_network_options(parser):
    parser.add_argument("--proxy", help="公开数据代理，支持 http://主机:端口 和 socks5://主机:端口")
    parser.add_argument("--ca-file", help="额外信任的 CA 证书文件（PEM 或 DER），仅本次任务生效")


def transfer_pool(args):
    if args.offline:
        return nullcontext(None)
    pool = DownloadPool(args.workers, args.proxy or "", args.ca_file)
    pool.cancel = getattr(args, "cancel", None)
    if pool._proxy.scheme:
        note = "，按 no_proxy 排除指定目标" if pool._bypass else ""
        print(f"公开数据使用 {pool._proxy.scheme.upper()} 代理{note}", flush=True)
    return pool


class DownloadPool:
    def __init__(self, workers, proxy="", ca_file=None):
        self.workers = workers
        self.cancel = None
        self._proxy, self._bypass = resolve_proxy(proxy)
        self._tls = create_tls_context(ca_file)
        self.executor = ThreadPoolExecutor(max_workers=workers, thread_name_prefix="archive")
        self._thread = local()
        self._lock = Lock()
        self._connections = []
        self._resume_at = {}
        self._reuse = bool(self._proxy.netloc) or not getproxies().get("https")
        self.received = 0

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.executor.shutdown(wait=True, cancel_futures=True)
        for connection in self._connections:
            connection.close()

    def wait_for_host(self, host):
        while True:
            self.check_cancelled()
            with self._lock:
                delay = self._resume_at.get(host, 0) - time.monotonic()
            if delay <= 0:
                return
            self.wait(delay)

    def check_cancelled(self):
        if self.cancel is not None and self.cancel.is_set():
            raise CancelledError()

    def wait(self, delay):
        if self.cancel is None:
            time.sleep(delay)
        elif self.cancel.wait(delay):
            raise CancelledError()

    def pause_host(self, host, delay):
        with self._lock:
            self._resume_at[host] = max(self._resume_at.get(host, 0), time.monotonic() + delay)

    def _read_url(self, url):
        opener = getattr(self._thread, "opener", None)
        if opener is None:
            if self._proxy.netloc:
                opener = build_opener(ProxyHandler({}), SecureRedirect(), self._handler())
            else:
                opener = build_opener(SecureRedirect(), HTTPSHandler(context=self._tls))
            self._thread.opener = opener
        with opener.open(url, timeout=30) as response:
            return response.read()

    def _handler(self):
        # urllib 的处理器持有所属 opener，每个线程使用独立实例。
        if not hasattr(self._thread, "handler"):
            self._thread.handler = DataHTTPSHandler(self._proxy, self._bypass, self._tls)
        return self._thread.handler

    def read(self, url):
        parts = urlsplit(url)
        if parts.scheme != "https":
            raise ValueError("公开数据仅接受 HTTPS 目标")
        self.wait_for_host(parts.netloc)
        if self._reuse and parts.netloc in (ARCHIVE_HOST, INDEX_HOST):
            if not hasattr(self._thread, "connections"):
                self._thread.connections = {}
            if parts.netloc not in self._thread.connections:
                if self._proxy.netloc:
                    connection = self._handler().connection(parts.netloc)
                else:
                    connection = HTTPSConnection(parts.netloc, timeout=30, context=self._tls)
                self._thread.connections[parts.netloc] = connection
                with self._lock:
                    self._connections.append(connection)
            connection = self._thread.connections[parts.netloc]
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


def get(url: str, pool: DownloadPool | None = None) -> bytes:
    if pool is None:
        with DownloadPool(1) as local_pool:
            return get(url, local_pool)
    for attempt in range(4):
        delay = 2**attempt
        try:
            return pool.read(url)
        except HTTPError as exc:
            retry = (exc.headers or {}).get("Retry-After", "")
            if retry.isdigit():
                delay = max(delay, int(retry))
            if exc.code in (429, 503):
                pool.pause_host(urlsplit(url).netloc, delay)
            if attempt == 3 or (exc.code != 429 and exc.code < 500):
                raise
        except (OSError, HTTPException) as exc:
            # urllib 会将证书错误包装在 URLError.reason，归档长连接直接抛出 SSL 异常。
            cause = exc if isinstance(exc, ssl.SSLCertVerificationError) else getattr(exc, "reason", None)
            if isinstance(cause, ssl.SSLCertVerificationError):
                raise certificate_error(urlsplit(url).hostname, cause) from exc
            if attempt == 3:
                raise
        pool.wait(delay)
