"""公开文件下载线程池。每个线程复用自己的归档连接，限流等待按主机共享。"""

from concurrent.futures import ThreadPoolExecutor
from http.client import HTTPException, HTTPSConnection
import ssl
from threading import Lock, local
import time
from urllib.error import HTTPError
from urllib.parse import urlsplit
from urllib.request import getproxies, urlopen


ARCHIVE_HOST = "data.binance.vision"


class DownloadPool:
    def __init__(self, workers):
        self.executor = ThreadPoolExecutor(max_workers=workers, thread_name_prefix="archive")
        self._thread = local()
        self._lock = Lock()
        self._connections = []
        self._resume_at = {}
        self._direct = not getproxies().get("https")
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

    def read(self, url):
        parts = urlsplit(url)
        self.wait_for_host(parts.netloc)
        if self._direct and parts.scheme == "https" and parts.netloc == ARCHIVE_HOST:
            connection = getattr(self._thread, "connection", None)
            if connection is None:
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
                data = read_url(url)
        else:
            # 保留 urllib 对系统代理、重定向及公开数据接口的处理。
            data = read_url(url)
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
