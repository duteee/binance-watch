"""公开数据的代理选择和 SOCKS5 连接。仅为当前任务创建连接，不替换全局 socket。"""

from http.client import HTTPSConnection
from ipaddress import ip_address, ip_network
import os
import socket
from urllib.parse import urlsplit
from urllib.request import HTTPSHandler, HTTPRedirectHandler


def env_value(name):
    for key in (name, name.upper()):
        if value := os.getenv(key, "").strip():
            return value
    return ""


def proxy_environment():
    for key in ("socks5_proxy", "https_proxy", "http_proxy", "all_proxy"):
        if key == "http_proxy" and os.getenv("REQUEST_METHOD"):
            continue
        if value := env_value(key):
            return key, value
    return "", ""


def normalize_proxy(value, *, source=""):
    value = value.strip()
    if not value:
        return ""
    if "://" not in value:
        value = ("socks5://" if source == "socks5_proxy" else "http://") + value
    try:
        parts = urlsplit(value)
        scheme = "socks5" if parts.scheme == "socks5h" else parts.scheme
        if (scheme in ("http", "socks5") and parts.hostname and parts.port and parts.username is None
                and (source != "socks5_proxy" or scheme == "socks5")
                and parts.path in ("", "/") and not any(ch in value for ch in "?#\\%")
                and all(32 < ord(ch) < 127 for ch in value)):
            return scheme + "://" + parts.netloc
    except ValueError:
        pass
    raise ValueError(f"{source or '代理地址'} 需要 HTTP 或 SOCKS5 地址及端口，不含账号、密码或路径")


def resolve_proxy(value):
    key, raw = ("", value) if value.strip() else proxy_environment()
    return urlsplit(normalize_proxy(raw, source=key)), env_value("no_proxy")


_PRIVATE = tuple(map(ip_network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7")))


def bypass_proxy(host, port, exclusions=""):
    """按目标地址判定内网，不在本地解析外部域名。"""
    host = host.lower().rstrip(".")
    try:
        addr = ip_address(host)
    except ValueError:
        addr = None
        if "." not in host or host.endswith((".localhost", ".local", ".lan", ".internal", ".localdomain", ".home.arpa")):
            return True
    else:
        addr = getattr(addr, "ipv4_mapped", None) or addr
        if addr.is_loopback or addr.is_link_local or addr.is_unspecified or any(addr in net for net in _PRIVATE):
            return True
    for entry in exclusions.split(","):
        name = entry.strip().lower()
        if name.count(":") == 1 or "]:" in name:
            name, _, required = name.rpartition(":")
            if required != str(port):
                continue
        name = name.strip("[]").rstrip(".")
        if name == "*":
            return True
        if addr is not None:
            try:
                if "/" in name:
                    if addr in ip_network(name, strict=False):
                        return True
                else:
                    ip = ip_address(name)
                    if addr == (getattr(ip, "ipv4_mapped", None) or ip):
                        return True
            except ValueError:
                continue
        else:
            name = name.removeprefix("*.").lstrip(".")
            if name and (host == name or host.endswith("." + name)):
                return True
    return False


def _receive(sock, size):
    data = bytearray()
    while len(data) < size:
        chunk = sock.recv(size - len(data))
        if not chunk:
            raise OSError("SOCKS5 握手中断")
        data.extend(chunk)
    return bytes(data)


def _connect_socks(sock, host, port):
    # RFC 1928。目标为域名时将域名交给代理解析，客户端只连接代理主机。
    sock.sendall(b"\x05\x01\x00")
    if _receive(sock, 2) != b"\x05\x00":
        raise OSError("SOCKS5 代理不接受无认证连接")
    try:
        ip = ip_address(host)
    except ValueError:
        name = host.encode("idna")
        if not 0 < len(name) <= 255:
            raise ValueError("无效的 SOCKS5 目标域名")
        address = bytes((3, len(name))) + name
    else:
        address = bytes((1 if ip.version == 4 else 4,)) + ip.packed
    sock.sendall(b"\x05\x01\x00" + address + port.to_bytes(2, "big"))
    version, status, reserved, kind = _receive(sock, 4)
    if version != 5 or reserved or kind not in (1, 3, 4):
        raise OSError("SOCKS5 代理回复格式错误")
    if status:
        raise OSError(f"SOCKS5 代理拒绝连接，状态码 {status}")
    length = _receive(sock, 1)[0] if kind == 3 else (4 if kind == 1 else 16)
    _receive(sock, length + 2)


class SocksHTTPSConnection(HTTPSConnection):
    def __init__(self, host, *, proxy, **kwargs):
        super().__init__(host, **kwargs)
        self.proxy = proxy

    def connect(self):
        with socket.create_connection((self.proxy.hostname, self.proxy.port), self.timeout) as sock:
            _connect_socks(sock, self.host, self.port)
            self.sock = self._context.wrap_socket(sock, server_hostname=self.host)


class DataHTTPSHandler(HTTPSHandler):
    """归档、接口和重定向的每个目标均应用同一份 no_proxy。"""

    def __init__(self, proxy, bypass, context):
        super().__init__(context=context)
        self.proxy = proxy
        self.bypass = bypass

    def connection(self, host, timeout=30):
        target = urlsplit("//" + host)
        port = target.port or 443
        if bypass_proxy(target.hostname, port, self.bypass):
            return HTTPSConnection(host, timeout=timeout, context=self._context)
        if self.proxy.scheme == "socks5":
            return SocksHTTPSConnection(host, proxy=self.proxy, timeout=timeout, context=self._context)
        conn = HTTPSConnection(self.proxy.hostname, self.proxy.port, timeout=timeout, context=self._context)
        conn.set_tunnel(target.hostname, port)
        return conn

    def https_open(self, req):
        return self.do_open(self.connection, req)


class SecureRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if urlsplit(newurl).scheme != "https":
            fp.close()
            raise ValueError("拒绝将公开数据请求重定向到非 HTTPS 地址")
        return super().redirect_request(req, fp, code, msg, headers, newurl)
