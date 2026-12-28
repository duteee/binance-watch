from contextlib import redirect_stdout
from http.server import BaseHTTPRequestHandler, HTTPServer
import io
import json
import os
from pathlib import Path
import socket
import ssl
from tempfile import TemporaryDirectory
from threading import Thread
import unittest
from unittest.mock import patch

import download
from data_proxy import bypass_proxy, normalize_proxy, resolve_proxy
from transfers import ARCHIVE_HOST, DownloadPool, get
from ui_jobs import DEFAULTS, load_settings, prepare, save_settings


class ProxyTests(unittest.TestCase):
    def setUp(self):
        # 让本机的排除列表不影响离线测试的路由。
        env = patch.dict(os.environ, {"no_proxy": "", "NO_PROXY": ""})
        env.start()
        self.addCleanup(env.stop)

    def test_validate(self):
        self.assertEqual(normalize_proxy("  "), "")
        self.assertEqual(normalize_proxy(" localhost:1234 "), "http://localhost:1234")
        self.assertEqual(normalize_proxy("http://[::1]:8080/"), "http://[::1]:8080")
        self.assertEqual(normalize_proxy("socks5h://localhost:1080"), "socks5://localhost:1080")
        for address in ("localhost", "http://:80", "localhost:0", "host:65536", "https://host:80",
                        "http://name:secret@host:80", "localhost:80/foo", "host:80?x", "host:80#abc",
                        "http://a b:80", "socks4://host:1080"):
            with self.subTest(address=address), self.assertRaises(ValueError) as error:
                normalize_proxy(address)
            self.assertNotIn("secret", str(error.exception))

    def test_standard_environment_and_internal_addresses(self):
        with patch.dict(os.environ, {"NO_PROXY": ".corp.example,edge.example:8443,198.51.100.0/24"}, clear=True):
            for name, address, expected in (
                ("ALL_PROXY", "socks5h://localhost:1080", "socks5://localhost:1080"),
                ("http_proxy", "localhost:8080", "http://localhost:8080"),
                ("HTTPS_PROXY", "http://localhost:8443", "http://localhost:8443"),
                ("socks5_proxy", "localhost:1081", "socks5://localhost:1081"),
            ):
                os.environ[name] = address
                route, exclusions = resolve_proxy("")
                self.assertEqual(route.geturl(), expected)
            self.assertTrue(bypass_proxy("files.corp.example", 443, exclusions))
            self.assertTrue(bypass_proxy("edge.example", 8443, exclusions))
            self.assertTrue(bypass_proxy("198.51.100.1", 443, exclusions))
            self.assertFalse(bypass_proxy("edge.example", 443, exclusions))
            self.assertFalse(bypass_proxy("notcorp.example", 443, exclusions))
            manual, rules = resolve_proxy("localhost:9999")
            self.assertEqual(manual.netloc, "localhost:9999")
            self.assertEqual(rules, exclusions)
            os.environ["socks5_proxy"] = "http://localhost:8080"
            with self.assertRaises(ValueError):
                resolve_proxy("")
        for host in ("localhost", "127.0.0.2", "::1", "::ffff:10.1.1.1", "fd00::1", "169.254.1.2",
                     "10.0.0.1", "172.31.2.3", "192.168.0.1", "files.local", "files.internal", "redis"):
            self.assertTrue(bypass_proxy(host, 443), host)
        self.assertFalse(bypass_proxy("172.32.0.1", 443))

    def test_desktop_jobs_and_offline_isolation(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "report.json").write_text("{}")
            (root / "futures").mkdir()
            fields = dict(DEFAULTS, cache=tmp, output=tmp, dataset=tmp, proxy="http://localhost:8111")
            save_settings(fields, root / "prefs")
            for mode in ("download", "update", "audit"):
                args = prepare(mode, load_settings(root / "prefs")).argv
                self.assertEqual(args[args.index("--proxy") + 1], fields["proxy"])
            fields.update(proxy="invalid", check="仅检查本地文件")
            for mode in ("convert", "audit"):
                self.assertNotIn("--proxy", prepare(mode, fields).argv)

    def test_preview_selection_and_precedence(self):
        pairs = [dict(symbol="AAAUSDT", baseAsset="AAA", quoteAsset="USDT", status="TRADING")]
        answers = [json.dumps({"symbols": pairs}), json.dumps([dict(symbol="AAAUSDT", quoteVolume="300000")])]
        for flags, expected in [([], "localhost:8080"), (["--proxy", "localhost:8181"], "localhost:8181")]:
            with patch.dict(os.environ, {"socks5_proxy": "localhost:8080", "no_proxy": "corp.example"}), redirect_stdout(io.StringIO()), \
                    patch("public_data.get", side_effect=answers) as fetch:
                self.assertEqual(download.main(["--dry-run", *flags]), 0)
            self.assertEqual([call.args[1]._proxy.netloc for call in fetch.call_args_list], [expected] * 2)
            self.assertTrue(all(call.args[1]._bypass == "corp.example" for call in fetch.call_args_list))

    def test_explicit_proxy_respects_exclusions_on_each_connection(self):
        for name, target, port, direct in [
            ("*", ARCHIVE_HOST, 443, True),
            ("*.corp.example", "Corp.Example.", 443, True),
            ("corp.example", "notcorp.example", 443, False),
            ("[2001:db8::1]:443", "2001:db8:0::1", 443, True),
            ("198.51.100.0/24", "198.51.100.2", 443, True),
            ("198.51.100.0/24", "api.example", 443, False),
            ("edge.example:8443", "edge.example", 443, False),
        ]:
            with self.subTest(name=name, target=target):
                self.assertEqual(bypass_proxy(target, port, name), direct)
        with patch.dict(os.environ, {"no_proxy": "*"}), patch("data_proxy.HTTPSConnection") as https, \
                DownloadPool(1, "http://localhost:8123") as pool:
            pool._handler().connection(ARCHIVE_HOST)
            self.assertEqual(https.call_args.args, (ARCHIVE_HOST,))
            https.return_value.set_tunnel.assert_not_called()

    def test_connect_for_non_excluded_archives_and_api(self):
        # 本机代理拒绝 CONNECT 即结束，实际测试中不向目标站发包。
        seen = []

        class Probe(BaseHTTPRequestHandler):
            def do_CONNECT(self):
                seen.append(self.path)
                self.send_error(403)

            def log_message(self, *args):
                pass

        with HTTPServer(("127.0.0.1", 0), Probe) as server:
            thread = Thread(target=server.serve_forever, args=(0.01,), daemon=True)
            thread.start()
            try:
                with patch.dict(os.environ, {"no_proxy": "corp.example"}), \
                        patch("transfers.HTTPSHandler", side_effect=AssertionError("unexpected default route")), \
                        DownloadPool(2, f"http://127.0.0.1:{server.server_port}") as pool:
                    for host in (ARCHIVE_HOST, "api.example.invalid"):
                        with self.assertRaisesRegex(OSError, "403"):
                            pool.executor.submit(pool.read, f"https://{host}/sample").result(timeout=4)
            finally:
                server.shutdown()
                thread.join()
        self.assertEqual(seen, [ARCHIVE_HOST + ":443", "api.example.invalid:443"])

    def test_tunnel_reused_for_checksum(self):
        with patch("data_proxy.HTTPSConnection") as https:
            conn = https.return_value
            response = conn.getresponse.return_value.__enter__.return_value
            response.status = 200
            response.read.return_value = b"ok"
            with DownloadPool(1, "localhost:3128") as pool:
                url = f"https://{ARCHIVE_HOST}/sample.zip"
                self.assertEqual(list(pool.executor.map(pool.read, (url, url + ".CHECKSUM"))), [b"ok", b"ok"])
            self.assertEqual(https.call_args.args, ("localhost", 3128))
            conn.set_tunnel.assert_called_once_with(ARCHIVE_HOST, 443)
            self.assertEqual(conn.request.call_count, 2)
            conn.close.assert_called_once()

    def test_socks5_download_redirect_retries_and_no_local_target_dns(self):
        seen = []

        class Proxy(BaseHTTPRequestHandler):
            def handle(self):
                if self.rfile.read(3) != b"\x05\x01\x00":
                    return
                self.wfile.write(b"\x05\x00")
                if self.rfile.read(4) != b"\x05\x01\x00\x03":
                    return
                host = self.rfile.read(self.rfile.read(1)[0]).decode()
                seen.append((host, int.from_bytes(self.rfile.read(2), "big")))
                if host == "refused.invalid":
                    self.wfile.write(b"\x05\x05\x00\x01\x00\x00\x00\x00\x00\x00")
                    return
                self.wfile.write(b"\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x50")
                super().handle()

            def do_GET(self):
                if self.path in ("/redirect", "/excluded"):
                    self.send_response(302)
                    target = "skip.invalid" if self.path == "/excluded" else "target.invalid"
                    self.send_header("Location", f"https://{target}:8443/next")
                    self.end_headers()
                    return
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b"ok")

            def log_message(self, *args):
                pass

        real_lookup = socket.getaddrinfo
        def local_lookup(host, *args, **kwargs):
            if host == "skip.invalid":
                raise OSError("direct excluded target")
            self.assertEqual(host, "127.0.0.1")
            return real_lookup(host, *args, **kwargs)

        # 测试代理直接返回响应，保留对 TLS 目标主机名的检查。
        with HTTPServer(("127.0.0.1", 0), Proxy) as server:
            thread = Thread(target=server.serve_forever, args=(0.01,), daemon=True)
            thread.start()
            try:
                with patch.dict(os.environ, {"no_proxy": "skip.invalid:8443"}), \
                        patch.object(socket, "getaddrinfo", local_lookup), patch("transfers.time.sleep"), \
                        patch.object(ssl.SSLContext, "wrap_socket", side_effect=lambda sock, **kw: sock.dup()) as tls, \
                        patch("transfers.create_tls_context", return_value=ssl.create_default_context()), \
                        patch("transfers.HTTPSHandler", side_effect=AssertionError("unexpected direct route")), \
                        DownloadPool(2, f"socks5://127.0.0.1:{server.server_port}") as pool:
                    url = f"https://{ARCHIVE_HOST}/sample.zip"
                    for target in (url, url + ".CHECKSUM", "https://api.invalid/redirect"):
                        self.assertEqual(pool.executor.submit(pool.read, target).result(timeout=4), b"ok")
                    with self.assertRaisesRegex(OSError, "direct excluded target"):
                        pool.read("https://api.invalid/excluded")
                    with self.assertRaisesRegex(OSError, "SOCKS5"):
                        get("https://refused.invalid/file", pool)
            finally:
                server.shutdown()
                thread.join()
        self.assertEqual(seen, [(ARCHIVE_HOST, 443)] * 2 + [("api.invalid", 443), ("target.invalid", 8443), ("api.invalid", 443)]
                         + [("refused.invalid", 443)] * 4)
        self.assertEqual([c.kwargs["server_hostname"] for c in tls.call_args_list], [s[0] for s in seen[:5]])
