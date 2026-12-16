"""隔离的 HTTPS 预览回归测试。证书和私钥只在临时目录生成。"""

from contextlib import redirect_stdout
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import io
import os
from pathlib import Path
import shutil
import ssl
import subprocess
from tempfile import TemporaryDirectory
from threading import Thread
import unittest
from unittest.mock import patch
from urllib.error import URLError

from data_tls import create_tls_context
import download
import transfers
from ui_jobs import DEFAULTS, prepare


class CertificateTests(unittest.TestCase):
    def test_verification_errors_do_not_retry(self):
        error = ssl.SSLCertVerificationError("self-signed certificate in certificate chain")
        for wrapped in (error, URLError(error)):
            with transfers.DownloadPool(1) as pool, patch.object(pool, "read", side_effect=wrapped) as read, \
                    patch("transfers.time.sleep") as wait:
                with self.assertRaisesRegex(ValueError, r"example.invalid.*可信 CA"):
                    transfers.get("https://example.invalid/test", pool)
                read.assert_called_once()
                wait.assert_not_called()

    def test_invalid_ca_and_offline_isolation(self):
        with TemporaryDirectory() as tmp:
            path = Path(tmp) / "证书.pem"
            for data in (None, b"", b"invalid", b"-----BEGIN PRIVATE KEY-----"):
                if data is not None:
                    path.write_bytes(data)
                with self.assertRaises(ValueError):
                    create_tls_context(path)
            (Path(tmp) / "futures").mkdir()
            fields = dict(DEFAULTS, cache=tmp, output=tmp, ca_file=str(path))
            self.assertNotIn("--ca-file", prepare("convert", fields).argv)
            self.assertIn(str(path), prepare("download", fields, preview=True).argv)

    def test_archive_and_api_share_context(self):
        for proxy in ("", "http://localhost:7890", "socks5://localhost:1080"):
            with patch("data_proxy.proxy_environment", return_value=("", "")), \
                    patch("transfers.getproxies", return_value={}), transfers.DownloadPool(1, proxy) as pool:
                self.assertTrue(pool._tls.check_hostname)
                self.assertEqual(pool._tls.verify_mode, ssl.CERT_REQUIRED)
                with patch("transfers.build_opener") as opener:
                    pool._read_url("https://example.invalid/")
                    handler = opener.call_args.args[-1]
                    self.assertIs(handler._context, pool._tls)
                if proxy:
                    self.assertIs(pool._handler().connection(transfers.ARCHIVE_HOST)._context, pool._tls)
                else:
                    with patch("transfers.HTTPSConnection") as conn:
                        conn.return_value.getresponse.return_value.__enter__.return_value.status = 200
                        conn.return_value.getresponse.return_value.__enter__.return_value.read.return_value = b"ok"
                        pool.read("https://" + transfers.ARCHIVE_HOST + "/test.zip")
                        self.assertIs(conn.call_args.kwargs["context"], pool._tls)

    @unittest.skipUnless(shutil.which("openssl"), "临时证书测试需要 OpenSSL")
    def test_preview_with_private_ca(self):
        class Handler(BaseHTTPRequestHandler):
            def handle(self):
                # 原生信任库可能在握手结束后拒绝证书并关闭连接。
                try:
                    super().handle()
                except ConnectionResetError:
                    pass

            def do_GET(self):
                if self.path.startswith("/exchangeInfo"):
                    data = b'{"symbols":[{"status":"TRADING","symbol":"AAAUSDT","quoteAsset":"USDT","baseAsset":"AAA"}]}'
                else:
                    data = b'[{"symbol":"AAAUSDT","quoteVolume":"300000"}]'
                self.send_response(200)
                self.end_headers()
                self.wfile.write(data)

            def log_message(self, *args):
                pass

        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            def openssl(*args):
                subprocess.run(["openssl", *args], cwd=tmp, check=True, capture_output=True, timeout=15)

            (root / "test.cnf").write_text("[req]\ndistinguished_name=dn\n[dn]\n", encoding="ascii")
            (root / "leaf.ext").write_text("subjectAltName=DNS:localhost\nbasicConstraints=CA:FALSE\n"
                                           "extendedKeyUsage=serverAuth\n", encoding="ascii")
            opts = ["-newkey", "rsa:2048", "-nodes", "-config", "test.cnf"]
            openssl("req", "-x509", "-days", "1", *opts, "-subj", "/CN=Test CA", "-keyout", "ca.key",
                    "-out", "ca.pem", "-addext", "basicConstraints=critical,CA:TRUE",
                    "-addext", "keyUsage=critical,keyCertSign,cRLSign", "-addext", "subjectKeyIdentifier=hash")
            openssl("req", "-new", *opts, "-subj", "/CN=localhost", "-keyout", "leaf.key", "-out", "leaf.csr")
            openssl("x509", "-req", "-in", "leaf.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial",
                    "-days", "1", "-extfile", "leaf.ext", "-out", "leaf.pem")
            ca = root / "ca.pem"
            der = root / "ca.cer"
            der.write_bytes(ssl.PEM_cert_to_DER_cert(ca.read_text(encoding="ascii")))
            chain = root / "chain.pem"
            chain.write_bytes((root / "leaf.pem").read_bytes() + ca.read_bytes())
            server_ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            server_ctx.load_cert_chain(chain, root / "leaf.key")
            with ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
                server.socket = server_ctx.wrap_socket(server.socket, server_side=True)
                thread = Thread(target=server.serve_forever, args=(0.02,), daemon=True)
                thread.start()
                try:
                    base = f"https://localhost:{server.server_port}"
                    with patch.dict(download.MARKETS, {"spot": ("spot", base)}), redirect_stdout(io.StringIO()), \
                            patch.dict(os.environ, {"SSL_CERT_FILE": "", "SSL_CERT_DIR": "", "no_proxy": "localhost,127.0.0.1"}):
                        args = ["--dry-run", "--cache", tmp, "--proxy", "http://127.0.0.1:1"]
                        with patch("data_tls._system_context", side_effect=ssl.create_default_context), \
                                self.assertRaisesRegex(ValueError, "self-signed certificate in certificate chain"):
                            download.main(args)
                        with self.assertRaisesRegex(ValueError, "证书验证失败"):
                            download.main(args)
                        for path in (ca, der):
                            self.assertEqual(download.main([*args, "--ca-file", str(path)]), 0)
                        with patch.dict(os.environ, {"SSL_CERT_FILE": str(ca)}):
                            self.assertEqual(download.main(args), 0)
                        with transfers.DownloadPool(1, "http://127.0.0.1:1", ca) as pool:
                            with self.assertRaisesRegex(ValueError, "证书验证失败"):
                                transfers.get(base.replace("localhost", "127.0.0.1"), pool)
                finally:
                    server.shutdown()
                    thread.join()
