"""只为当前下载任务配置可信证书，不修改进程或系统的信任设置。"""

import os
from pathlib import Path
import ssl
import sys


def load_extra_ca(context, filename):
    """支持 PEM 证书包和单张 DER 证书。只接收用户明确指定的公开证书。"""
    try:
        path = Path(filename).expanduser()
        data = path.read_bytes()
        if not data:
            raise ValueError("可信 CA 证书文件为空。")
        if b"PRIVATE KEY-----" in data:
            raise ValueError("请只选择公开 CA 证书，文件中不能包含私钥。")
        if b"-----BEGIN CERTIFICATE-----" in data:
            context.load_verify_locations(cafile=str(path))
        else:
            context.load_verify_locations(cadata=data)
    except (OSError, RuntimeError) as exc:
        raise ValueError(f"无法加载可信 CA 文件 {filename}，请检查文件路径和证书格式（PEM 或 DER）。") from exc


def _system_context():
    if sys.platform in ("win32", "darwin") and not os.getenv("SSL_CERT_DIR"):
        try:
            import truststore
        except ImportError:
            # 部分 Python 安装仅在 pip 中附带 truststore。无此组件时仍可用标准库。
            try:
                from pip._vendor import truststore
            except ImportError:
                truststore = None
        if truststore is not None:
            return truststore.SSLContext(ssl.PROTOCOL_TLS_CLIENT)

    context = ssl.create_default_context()
    if not os.getenv("SSL_CERT_FILE") and not os.getenv("SSL_CERT_DIR") and not context.cert_store_stats()["x509_ca"]:
        try:
            import certifi
        except ImportError:
            pass
        else:
            context.load_verify_locations(cafile=certifi.where())
    return context


def create_tls_context(ca_file=""):
    """预览、下载及复核共用同一套验证规则，额外 CA 不替换系统根证书。"""
    context = _system_context()
    env_file = os.getenv("SSL_CERT_FILE", "").strip()
    # OpenSSL 的默认路径可能静默略过缺失的 SSL_CERT_FILE。
    if env_file:
        load_extra_ca(context, env_file)
    if ca_file:
        load_extra_ca(context, ca_file)
    return context


def certificate_error(host, error):
    reason = getattr(error, "verify_message", None) or str(error)
    code = getattr(error, "verify_code", None)
    if code in (2, 18, 19, 20, 21) or any(
            word in reason.lower() for word in ("self-signed", "not trusted", "untrusted", "不受信任")):
        hint = ("无法确认签发机构。若网络使用自有 CA，请在「网络代理 → 可信 CA 证书」"
                "选择管理员提供的证书，或使用 --ca-file。")
    elif code in (9, 10):
        hint = "请检查系统时间和证书有效期。"
    elif code in (62, 64):
        hint = "证书与目标地址不匹配，请核对网络和代理设置。"
    else:
        hint = "请核对系统信任库和「网络代理」中的可信 CA 证书。"
    return ValueError(f"{host} 的 HTTPS 证书验证失败。{hint}（{reason}）")
