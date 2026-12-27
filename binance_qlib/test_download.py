"""离线测试。python -m unittest discover -s binance_qlib"""

from contextlib import redirect_stdout
from datetime import date, timedelta
import hashlib
import io
import json
import math
from pathlib import Path
import struct
from tempfile import TemporaryDirectory
from threading import Barrier, Lock
import unittest
from unittest.mock import patch
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlparse
from zipfile import ZipFile

import download
import public_data
import qlib_bin
import transfers


DAY = date(2025, 1, 1)
START = qlib_bin.day_start(DAY)


def bar(minute, scale=1, volume=2):
    return [minute * 60_000 * scale, "10", "12", "8", "11", volume, 0, "21", 5, 0, 0, 0]


def zipped(*rows, header=False):
    stream = io.BytesIO()
    with ZipFile(stream, "w") as z:
        lines = ["open_time,open,high,low,close,volume,close_time,quote_volume"] if header else []
        lines.extend(",".join(map(str, row)) for row in rows)
        z.writestr("part.csv", "\n".join(lines))
    return stream.getvalue()


def missing():
    return HTTPError("https://example.invalid/", 404, "Not Found", {}, None)


class DownloadTests(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_symbol_formats(self):
        self.assertEqual(public_data.check_symbol("ethusdt_261225"), "ETHUSDT_261225")
        self.assertEqual(public_data.check_symbol("新币USDT"), "新币USDT")
        with self.assertRaises(ValueError):
            public_data.check_symbol("../FAKEUSDT")

    def test_discovery(self):
        bases = ["AAA", "BBB", "CCC", "DDD", "USDC", "XYZUP", "STOP", "WRONG", "新币"]
        pairs = [dict(symbol=b + "USDT", quoteAsset="USDT", baseAsset=b, status="TRADING")
                 for b in bases]
        pairs[6]["status"] = "BREAK"
        pairs[7]["quoteAsset"] = "USDC"
        volumes = [199999, 200000, 5000000, 5000001] + [300000] * 5
        tickers = [dict(symbol=p["symbol"], quoteVolume=str(v)) for p, v in zip(pairs, volumes)]
        with patch("public_data.get", side_effect=[json.dumps({"symbols": pairs}), json.dumps(tickers)]):
            self.assertEqual(public_data.discover("spot", 200000, 5000000),
                             ["BBBUSDT", "CCCUSDT", "新币USDT"])

    def test_default_preview_includes_every_match(self):
        pairs = [dict(symbol=f"TEST{i}USDT", quoteAsset="USDT", baseAsset=f"TEST{i}", status="TRADING")
                 for i in range(150)]
        tickers = [dict(symbol=p["symbol"], quoteVolume="300000") for p in pairs]
        out = io.StringIO()
        with patch("public_data.get", side_effect=[json.dumps({"symbols": pairs}), json.dumps(tickers)]):
            with redirect_stdout(out):
                download.main(["--dry-run", "--end", "2025-01-01", "--output", str(self.root / "out")])
        self.assertIn("2024-12-03 至 2025-01-01", out.getvalue())
        self.assertIn("150 个交易对", out.getvalue())
        self.assertFalse((self.root / "out").exists())

    def test_archive_checksum_and_cache(self):
        data = zipped(bar(START))
        sha = hashlib.sha256(data).hexdigest().encode() + b"  file.zip"
        args = (self.root, "futures", "AAAUSDT", "2025-01")
        with patch("public_data.get", side_effect=[data, sha]) as get:
            self.assertEqual(public_data.archive(*args), data)
            self.assertEqual(public_data.archive(*args), data)
            self.assertEqual(get.call_count, 2)
            self.assertIn("/futures/um/monthly/klines/AAAUSDT/1m/AAAUSDT-1m-2025-01.zip",
                          get.call_args_list[0].args[0])
        next(self.root.rglob("*.zip")).write_bytes(b"broken")
        with patch("public_data.get", side_effect=[data, b"bad"]):
            with self.assertRaisesRegex(ValueError, "SHA-256"):
                public_data.archive(*args)

    def test_monthly_and_daily_to_qlib(self):
        # 12 月月包为毫秒，1 月日包为微秒。仅保留跨年区间内的记录。
        month = zipped(bar(START - 3000), bar(START - 1), header=True)
        day = zipped(bar(START + 1, 1000, volume=0))
        output = self.root / "dataset"
        def by_period(cache, market, symbol, period, **kwargs):
            return {"2024-12": month, "2025-01-01": day}[period]

        with patch("public_data.archive", side_effect=by_period) as archive:
            with redirect_stdout(io.StringIO()):
                code = download.main(["--symbols", "aaausdt", "--end", "2025-01-01",
                                      "--days", "3", "--output", str(output)])
        self.assertEqual(code, 0)
        self.assertCountEqual([c.args[-1] for c in archive.call_args_list], ["2024-12", "2025-01-01"])
        lines = (output / "calendars/1min.txt").read_text().splitlines()
        self.assertEqual(len(lines), 4320)
        self.assertEqual(lines[2880], "2025-01-01 00:00:00")
        self.assertEqual((output / "instruments/all.txt").read_text(),
                         "AAAUSDT\t2024-12-31 23:59:00\t2025-01-01 00:01:00\n")
        folder = output / "features/aaausdt"
        offset, first, gap, last = struct.unpack("<4f", (folder / "close.1min.bin").read_bytes())
        self.assertEqual((offset, first, last), (2879, 11, 11))
        self.assertTrue(math.isnan(gap))
        vwap = struct.unpack("<4f", (folder / "vwap.1min.bin").read_bytes())
        self.assertEqual(vwap[1], 10.5)
        self.assertTrue(math.isnan(vwap[-1]))
        report = json.loads((output / "report.json").read_text(encoding="utf-8"))
        item = report["symbols"][0]
        self.assertEqual(item["window_absent_minutes"], 4318)
        self.assertEqual(item["unverified_minutes"], 2879)
        self.assertEqual(item["missing_minutes"], 1439)
        self.assertEqual([gap["kind"] for gap in item["gaps"]], ["internal", "trailing"])

    def test_missing_month_and_day_rest_pagination(self):
        page1 = [bar(START + i) for i in range(1000)]
        page2 = [bar(START + i) for i in range(1000, 1440)]
        data = zipped(bar(START + 1440))
        sha = hashlib.sha256(data).hexdigest().encode()
        responses = [missing(), missing(), json.dumps(page1), json.dumps(page2), data, sha]
        plan = public_data.archive_plan(DAY, DAY + timedelta(days=1), date(2025, 2, 1))
        with patch("public_data.get", side_effect=responses) as get, transfers.DownloadPool(1) as pool:
            rows = list(public_data.history(self.root, "spot", "AAAUSDT", plan, pool))
        self.assertEqual(len(rows), 1441)
        query = parse_qs(urlparse(get.call_args_list[3].args[0]).query)
        self.assertEqual(int(query["startTime"][0]), (START + 1000) * 60_000)
        self.assertEqual(int(query["endTime"][0]), (START + 1440) * 60_000 - 1)
        # 接口补取的第一天和 ZIP 日包都可以脱网重建。
        output = self.root / "offline"
        with patch("public_data.get") as offline_get, redirect_stdout(io.StringIO()):
            code = download.main(["--offline", "--cache", str(self.root), "--output", str(output)])
        offline_get.assert_not_called()
        self.assertEqual(code, 0)
        report = json.loads((output / "report.json").read_text(encoding="utf-8"))
        self.assertEqual(report["symbols"][0]["rows"], 1441)

    def test_parallel_files_share_one_limit_and_match_serial(self):
        lock = Lock()
        barrier = Barrier(3, timeout=5)
        active = peak = 0

        def fetch(cache, market, symbol, period, *, pool):
            nonlocal active, peak
            if period == "2025-01":
                return None  # 两个交易对均回退到日包
            with lock:
                active += 1
                peak = max(peak, active)
            try:
                if parallel:
                    barrier.wait()
                return zipped(bar(START + (int(period[-2:]) - 1) * 1440))
            finally:
                with lock:
                    active -= 1

        for parallel in (False, True):
            out = self.root / str(parallel)
            with patch("public_data.archive", side_effect=fetch), redirect_stdout(io.StringIO()):
                code = download.main(["--symbols", "AAAUSDT", "BBBUSDT", "--days", "3",
                                      "--end", "2025-01-03", "--workers", "3" if parallel else "1",
                                      "--output", str(out)])
            self.assertEqual(code, 0)
            self.assertEqual(peak, 3 if parallel else 1)
        serial = self.root / "False"
        for file in serial.rglob("*"):
            if file.is_file() and file.name != "report.json":
                self.assertEqual(file.read_bytes(), (self.root / "True" / file.relative_to(serial)).read_bytes())

    @patch("data_proxy.proxy_environment", new=lambda: ("", ""))
    def test_archive_connection_reused_and_closed(self):
        url = f"https://{transfers.ARCHIVE_HOST}/data/sample.zip"
        with patch("transfers.getproxies", return_value={}), patch("transfers.HTTPSConnection") as https:
            connection = https.return_value
            response = connection.getresponse.return_value.__enter__.return_value
            response.status = 200
            response.read.return_value = b"data"
            with transfers.DownloadPool(1) as pool:
                data = list(pool.executor.map(pool.read, [url, url + ".CHECKSUM"]))
                self.assertEqual(data, [b"data", b"data"])
            self.assertEqual(https.call_count, 1)
            self.assertEqual(connection.request.call_count, 2)
            connection.close.assert_called_once()

    @patch("data_proxy.proxy_environment", new=lambda: ("", ""))
    def test_host_backoff_and_retry(self):
        now = [0]
        def advance(seconds):
            now[0] += seconds

        url = "https://example.invalid/file"
        busy = HTTPError(url, 429, "rate limited", {"Retry-After": "3"}, None)
        with transfers.DownloadPool(2) as pool, patch("transfers.time.monotonic", lambda: now[0]), \
                patch("transfers.time.sleep", advance), patch.object(pool, "_read_url", side_effect=[busy, b"abc"]):
            self.assertEqual(transfers.get(url, pool), b"abc")
            self.assertEqual(now[0], 3)
            self.assertEqual(pool.received, 3)
            pool.pause_host("example.invalid", 4)
            pool.wait_for_host("other.invalid")
            self.assertEqual(now[0], 3)
            pool.wait_for_host("example.invalid")
            self.assertEqual(now[0], 7)

    def test_offline_all_symbols_and_overlapping_archives(self):
        cache = self.root / "原始 数据"
        output = self.root / "Qlib 数据"
        output.mkdir()
        save = public_data.save_cache
        a = cache / "futures/AAAUSDT"
        save(a / "AAAUSDT-1m-2025-01.zip", zipped(bar(START), bar(START + 1)))
        save(a / "AAAUSDT-1m-2025-01-01.zip", zipped(bar(START)))
        save(cache / "futures/新币USDT/新币USDT-1m-2025-01-02.zip", zipped(bar(START + 1440)))
        save(cache / "spot/OTHERUSDT/OTHERUSDT-1m-2024-12.zip", zipped(bar(START - 1)))
        args = ["--offline", "--market", "futures", "--cache", str(cache), "--output", str(output)]
        with patch("public_data.get") as get, redirect_stdout(io.StringIO()):
            self.assertEqual(download.main(args), 0)
            with self.assertRaisesRegex(ValueError, "输出目录非空"):
                download.main(args)
        get.assert_not_called()
        report = json.loads((output / "report.json").read_text(encoding="utf-8"))
        self.assertEqual(report["selection"], "offline")
        self.assertEqual((report["start_utc"], report["end_utc"]), ("2025-01-01", "2025-01-31"))
        self.assertEqual([(s["symbol"], s["rows"]) for s in report["symbols"]],
                         [("AAAUSDT", 2), ("新币USDT", 1)])

    def test_offline_range_and_corrupt_cache(self):
        cache = self.root / "cache"
        output = self.root / "out"
        path = cache / "spot/AAAUSDT/AAAUSDT-1m-2025-01.zip"
        public_data.save_cache(path, zipped(bar(START), bar(START + 1440)))
        broken = cache / "spot/BBBUSDT/BBBUSDT-1m-2025-01-02.zip"
        public_data.save_cache(broken, zipped(bar(START + 1440)))
        broken.write_bytes(b"bad")
        with patch("public_data.get") as get, redirect_stdout(io.StringIO()):
            code = download.main(["--offline", "--days", "1", "--end", "2025-01-02",
                                  "--cache", str(cache), "--output", str(output)])
        get.assert_not_called()
        self.assertEqual(code, 1)
        report = json.loads((output / "report.json").read_text(encoding="utf-8"))
        self.assertEqual(report["symbols"][0]["rows"], 1)
        self.assertIn("SHA-256", report["symbols"][1]["error"])

    def test_duplicate_or_invalid_time_is_rejected(self):
        with self.assertRaises(ValueError):
            qlib_bin.write_symbol(self.root, "AAAUSDT", [bar(START)] * 2, DAY, ["minute"])
        with self.assertRaises(ValueError):
            qlib_bin.minute_of([START * 60_000 + 1])

    def test_failures_are_reported_and_excluded(self):
        with patch("dataset_builder.history", side_effect=[[], OSError("unavailable"), [bar(START)]]):
            with redirect_stdout(io.StringIO()):
                result = download.main(["--symbols", "AAAUSDT", "BBBUSDT", "CCCUSDT",
                                        "--days", "1", "--end", str(DAY), "--workers", "1",
                                        "--output", str(self.root / "test")])
        self.assertEqual(result, 1)
        report = json.loads((self.root / "test/report.json").read_text(encoding="utf-8"))
        self.assertEqual(report["symbols"][0]["rows"], 0)
        self.assertIn("unavailable", report["symbols"][1]["error"])
        self.assertTrue((self.root / "test/instruments/all.txt").read_text().startswith("CCCUSDT"))


if __name__ == "__main__":
    unittest.main()
