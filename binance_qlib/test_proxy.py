from contextlib import redirect_stdout
from http.server import BaseHTTPRequestHandler, HTTPServer
import io
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread
import unittest
from unittest.mock import patch

import download
from transfers import ARCHIVE_HOST, DownloadPool, normalize_proxy, PROXY_ENV
from ui_jobs import DEFAULTS, load_settings, prepare, save_settings


class ProxyTests(unittest.TestCase):
    def test_validate(self):
        self.assertEqual(normalize_proxy("  "), "")
        self.assertEqual(normalize_proxy(" localhost:1234 "), "http://localhost:1234")
        self.assertEqual(normalize_proxy("http://[::1]:8080/"), "http://[::1]:8080")
        for address in ("localhost", "http://:80", "localhost:0", "host:65536", "https://host:80",
                        "http://name:secret@host:80", "localhost:80/foo", "host:80?x", "host:80#abc",
                        "http://a b:80", "socks5://host:1080"):
            with self.subTest(address=address), self.assertRaises(ValueError) as error:
                normalize_proxy(address)
            self.assertNotIn("secret", str(error.exception))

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
            with patch.dict(os.environ, {PROXY_ENV: "localhost:8080"}), redirect_stdout(io.StringIO()), \
                    patch("public_data.get", side_effect=answers) as fetch:
                self.assertEqual(download.main(["--dry-run", *flags]), 0)
            self.assertEqual([call.args[1]._proxy.netloc for call in fetch.call_args_list], [expected] * 2)

    def test_connect_for_archives_and_api_even_with_no_proxy(self):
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
                with patch.dict(os.environ, {"no_proxy": "*", "NO_PROXY": "*"}), \
                        patch("transfers.read_url", side_effect=AssertionError("unexpected default route")), \
                        DownloadPool(2, f"http://127.0.0.1:{server.server_port}") as pool:
                    for host in (ARCHIVE_HOST, "api.example.invalid"):
                        with self.assertRaisesRegex(OSError, "403"):
                            pool.executor.submit(pool.read, f"https://{host}/sample").result(timeout=4)
            finally:
                server.shutdown()
                thread.join()
        self.assertEqual(seen, [ARCHIVE_HOST + ":443", "api.example.invalid:443"])

    def test_tunnel_reused_for_checksum(self):
        with patch("transfers.HTTPSConnection") as https:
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
