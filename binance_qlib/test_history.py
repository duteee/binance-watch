"""多年区间、历史合约、断点续传。所有网络响应均由测试提供。"""

from concurrent.futures import CancelledError
from contextlib import redirect_stderr, redirect_stdout
from datetime import date
import io
import json
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Event
import unittest
from unittest.mock import patch
from urllib.parse import parse_qs, urlsplit

import archive_index
import checkpoints
import download
import maintain
from planning import range_start
from public_data import save_cache, settlements
from test_download import DAY, START, bar, zipped
from ui_jobs import CUSTOM, DEFAULTS, prepare


class HistoryTests(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.out, self.cache = self.root / "dataset", self.root / "cache"
        self.args = ["--output", str(self.out), "--cache", str(self.cache), "--workers", "1"]
        self.log = io.StringIO()
        stdout = redirect_stdout(self.log)
        stdout.__enter__()
        self.addCleanup(stdout.__exit__, None, None, None)
        for target in ("archive_index.get", "public_data.get"):
            guard = patch(target, side_effect=AssertionError("unexpected network"))
            guard.start()
            self.addCleanup(guard.stop)

    def report(self, name="report.json"):
        return json.loads((self.out / name).read_text(encoding="utf-8"))

    def test_calendar_years_numeric_days_and_invalid_ranges(self):
        for options, first in [(["--days", "731"], "2023-01-01"), (["--years", "1"], "2024-01-01"),
                               (["--years", "5"], "2020-01-01"), (["--start", "2019-07-01"], "2019-07-01")]:
            args = download.parse_args([*options, "--end", "2024-12-31"], DAY)
            self.assertEqual(str(range_start(args, args.end)), first)
        for options in (["--days", "0"], ["--years", "-1"], ["--days", "10", "--years", "1"],
                        ["--start", "2024-12-31", "--days", "5"], ["--start", "2024-03-01", "--end", "2024-02-29"],
                        ["--resume", "test", "--end", "2024-01-01"], ["--include-delisted"],
                        ["--market", "futures", "--include-delisted", "--min-volume", "1"]):
            with self.subTest(options=options), redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
                download.parse_args(options, DAY)

    def test_desktop_options(self):
        fields = dict(DEFAULTS, output=str(self.out), cache=str(self.cache))
        for span, option in [("1095", "--days"), ("5 年", "--years"), ("全部历史", "--all-history")]:
            job = prepare("download", dict(fields, days=span), True)
            self.assertIn(option, job.argv)
        job = prepare("download", dict(fields, days=CUSTOM, start="2020-02-29", end="2025-01-01",
                                       include_delisted="1", min="500"))
        self.assertIn("--include-delisted", job.argv)
        self.assertNotIn("--min-volume", job.argv)
        self.assertIn("2020-02-29", job.argv)
        with self.assertRaisesRegex(ValueError, "开始日"):
            prepare("download", dict(fields, days=CUSTOM, start="2024-02-01", end="2023-12-31"))
        with self.assertRaisesRegex(ValueError, "未完成"):
            prepare("download", fields, resume=self.root)

    def test_multiyear_offline_preview_is_read_only(self):
        save_cache(self.cache / "spot/AAAUSDT/AAAUSDT-1m-2025-01.zip", zipped(bar(START)))
        self.assertEqual(download.main([*self.args, "--offline", "--days", "731", "--end", "2025-01-01",
                                        "--dry-run"]), 0)
        self.assertIn("2023-01-02 至 2025-01-01", self.log.getvalue())
        self.assertIn("预计新增磁盘占用", self.log.getvalue())
        self.assertFalse(self.out.exists())

    def test_s3_catalog_pagination_and_daily_only_symbols(self):
        def response(url, pool):
            params = parse_qs(urlsplit(url).query)
            prefix = params["prefix"][0]
            continuation = params.get("continuation-token")
            more = "monthly" in prefix and not continuation
            if continuation:
                self.assertEqual(continuation, ["a/b+="])
            name = "NEWUSDT" if "daily" in prefix else "BTCUSDT" if more else "OLDUSDT_231229"
            return f"""<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
                <Prefix>{prefix}</Prefix><IsTruncated>{str(more).lower()}</IsTruncated>
                <NextContinuationToken>a/b+=</NextContinuationToken>
                <CommonPrefixes><Prefix>{prefix}{name}/</Prefix></CommonPrefixes>
                <CommonPrefixes><Prefix>{prefix}ABCUSDC/</Prefix></CommonPrefixes></ListBucketResult>"""
        with patch("archive_index.get", side_effect=response):
            self.assertEqual(archive_index.futures_symbols(None), {"NEWUSDT", "BTCUSDT", "OLDUSDT_231229"})
        with patch("archive_index.get", return_value="<html/>"), self.assertRaises(ValueError):
            archive_index.futures_symbols(None)

    def test_history_uses_earliest_archive_and_onboard_and_excludes_cached_bytes(self):
        info = [{"symbol": "AAAUSDT", "quoteAsset": "USDT", "status": "TRADING",
                 "onboardDate": START * 60_000}]
        inventory = {"first": "2024-01-01", "files": {"2025-01": 100}}
        save_cache(self.cache / "futures/AAAUSDT/AAAUSDT-1m-2025-01.zip", zipped(bar(START)))
        with patch("download.exchange_info", return_value=info), patch("archive_index.inventory", return_value=inventory):
            code = download.main([*self.args, "--market", "futures", "--symbols", "AAAUSDT", "--all-history",
                                  "--end", "2025-01-31", "--dry-run"])
        self.assertEqual(code, 0)
        self.assertIn("2025-01-01 至 2025-01-31", self.log.getvalue())
        self.assertIn("预计下载 0 个包", self.log.getvalue())
        self.assertFalse(self.out.exists())

    def test_historical_only_symbol_and_update_preserve_uncertain_tail(self):
        def listed(market, symbol, cadence, pool, **kwargs):
            if cadence == "monthly":
                return [("2025-01", 50000)]
            return [("2025-01-01", 25)]

        with patch("download.exchange_info", return_value=[]), \
                patch("archive_index.futures_symbols", return_value={"OLDUSDT"}), \
                patch("archive_index.files", side_effect=listed), \
                patch("public_data.archive", return_value=zipped(bar(START), bar(START + 2))) as fetch:
            code = download.main([*self.args, "--market", "futures", "--include-delisted", "--all-history",
                                  "--end", "2025-01-03", "--strict"])
        self.assertEqual(code, 2)
        self.assertEqual([c.args[-1] for c in fetch.call_args_list], ["2025-01"])
        item = self.report()["symbols"][0]
        self.assertEqual(item["archive_end"], "2025-01-01")
        self.assertEqual(item["missing_minutes"], 1)
        self.assertEqual(item["unverified_tail_minutes"], 4317)
        self.assertEqual(maintain.main([*self.args, "--offline"]), 2)
        self.assertEqual(self.report("audit.json")["symbols"][0]["missing_minutes"], 1)
        with patch("maintain.exchange_info", return_value=[]), patch("dataset_builder.history") as history:
            self.assertEqual(maintain.main([*self.args, "--update", "--end", "2025-01-04"]), 2)
            history.assert_not_called()
        self.assertEqual(self.report()["symbols"][0]["unverified_tail_minutes"], 5757)

    def test_official_delivery_trims_monthly_placeholders_and_offline_rebuild(self):
        pairs = [{"symbol": "OLDUSDT", "quoteAsset": "USDT", "status": "SETTLING",
                  "onboardDate": (START + 1) * 60_000, "deliveryDate": (START + 3) * 60_000}]
        data = zipped(bar(START), bar(START + 1, volume=0), bar(START + 2), bar(START + 3, volume=0),
                      bar(START + 1440, volume=0))
        save_cache(self.cache / "futures/OLDUSDT/OLDUSDT-1m-2025-01-01.zip", data)
        with patch("download.exchange_info", return_value=pairs):
            code = download.main([*self.args, "--market", "futures", "--include-delisted", "--symbols",
                                  "OLDUSDT", "--start", "2024-12-31", "--end", "2025-01-03", "--strict"])
        self.assertEqual(code, 0)
        item = self.report()["symbols"][0]
        self.assertEqual((item["rows"], item["last"]), (2, "2025-01-01 00:02:00"))
        self.assertEqual((item["pre_listing_minutes"], item["post_delivery_minutes"]), (1441, 4317))
        self.assertEqual(item["skipped_pre_listing_rows"], 1)
        self.assertEqual(maintain.main([*self.args, "--offline"]), 0)
        with patch("maintain.exchange_info", return_value=[]), patch("dataset_builder.history") as history:
            self.assertEqual(maintain.main([*self.args, "--update", "--end", "2025-01-04"]), 0)
            history.assert_not_called()
        self.assertEqual(self.report()["symbols"][0]["skipped_pre_listing_rows"], 1)
        # The next exchange directory may no longer contain this contract.
        refreshed = self.root / "refreshed"
        with patch("download.exchange_info", return_value=[]), \
                patch("archive_index.files", return_value=[("2025-01-01", 25)]):
            download.main(["--market", "futures", "--cache", str(self.cache), "--symbols", "OLDUSDT",
                           "--output", str(refreshed), "--start", "2025-01-01", "--end", "2025-01-01"])
        refreshed_item = json.loads((refreshed / "report.json").read_text(encoding="utf-8"))["symbols"][0]
        self.assertEqual(refreshed_item["rows"], 2)
        self.assertEqual(refreshed_item["delivery_ms"], pairs[0]["deliveryDate"])
        rebuilt = self.root / "rebuilt"
        self.assertEqual(download.main(["--market", "futures", "--cache", str(self.cache), "--offline",
                                        "--output", str(rebuilt), "--strict"]), 0)
        result = json.loads((rebuilt / "report.json").read_text(encoding="utf-8"))
        self.assertEqual(result["symbols"][0]["rows"], 2)
        self.assertEqual(result["symbols"][0]["skipped_pre_listing_rows"], 1)

    def test_resume_trims_pre_listing_monthly_rows_and_preserves_real_gaps(self):
        onboard = START + 1442
        pair = {"symbol": "AAAUSDT", "quoteAsset": "USDT", "status": "TRADING",
                "onboardDate": onboard * 60_000}
        with patch("download.exchange_info", return_value=[pair]), \
                patch("dataset_builder.history", side_effect=OSError("interrupted")):
            self.assertEqual(download.main([*self.args, "--market", "futures", "--symbols", "AAAUSDT",
                                            "--start", str(DAY), "--end", "2025-01-03"]), 1)

        # 月包既可能有前几天的占位行情，也可能在上线前一分钟有成交。
        rows = [bar(START, volume=0), bar(onboard - 1), bar(onboard, volume=0)]
        rows.extend(bar(i) for i in range(onboard + 2, START + 3 * 1440))
        save_cache(self.cache / "futures/AAAUSDT/AAAUSDT-1m-2025-01.zip", zipped(*rows))
        self.assertEqual(download.main(["--resume", str(self.out), "--strict"]), 2)
        item = self.report()["symbols"][0]
        self.assertEqual((item["first"], item["pre_listing_minutes"]), ("2025-01-02 00:02:00", 1442))
        self.assertEqual(item["skipped_pre_listing_rows"], 2)
        self.assertEqual((item["rows"], item["missing_minutes"]), (2877, 1))
        self.assertEqual([(g["kind"], g["start_utc"]) for g in item["gaps"]],
                         [("internal", "2025-01-02 00:03:00")])
        self.assertFalse((self.out / checkpoints.MANIFEST).exists())
        self.assertEqual(maintain.main([*self.args, "--offline"]), 2)
        self.assertTrue(self.report("audit.json")["symbols"][0]["hash_verified"])

    def test_new_listing_or_official_delivery_supersedes_cached_boundary(self):
        ms = START * 60_000
        cached = {s: {"delivery_ms": ms} for s in ["RELISTUSDT", "OLDUSDT", "ACTIVEUSDT"]}
        pairs = [{"symbol": "OLDUSDT", "status": "SETTLED", "deliveryDate": ms + 60_000}]
        result = settlements(pairs, inactive={"RELISTUSDT", "OLDUSDT"},
                             listings={"RELISTUSDT": ms + 60_000}, cached=cached)
        self.assertEqual(set(result), {"OLDUSDT"})
        self.assertEqual(result["OLDUSDT"]["delivery_ms"], ms + 60_000)

    def test_indexed_month_and_daily_zip_do_not_overlap(self):
        def response(url, pool):
            prefix = parse_qs(urlsplit(url).query)["prefix"][0]
            periods = ["2024-12"] if "monthly" in prefix else ["2024-12-31", "2025-01-01"]
            keys = "".join(f"<Contents><Key>{prefix}{p}.zip</Key><Size>32</Size></Contents>"
                           f"<Contents><Key>{prefix}{p}.zip.CHECKSUM</Key><Size>80</Size></Contents>"
                           for p in periods)
            return f"<ListBucketResult><Prefix>{prefix}</Prefix><IsTruncated>false</IsTruncated>{keys}</ListBucketResult>"
        with patch("archive_index.get", side_effect=response):
            result = archive_index.inventory("futures", "OLDUSDT", True, None)
        self.assertEqual(result["files"], {"2024-12": 32, "2025-01-01": 32})
        self.assertEqual(result["last"], "2025-01-01")

    def test_resume_freezes_range_and_validates_finished_columns(self):
        first = [bar(START + i) for i in range(1440)]
        with patch("dataset_builder.history", side_effect=[first, first, OSError("lost")]):
            self.assertEqual(download.main([*self.args, "--symbols", "AAAUSDT", "BBBUSDT", "CCCUSDT",
                                            "--days", "1", "--end", str(DAY)]), 1)
        with self.assertRaisesRegex(ValueError, "未完成"):
            maintain.main([*self.args, "--offline"])
        broken = self.out / "features/bbbusdt/low.1min.bin"
        broken.write_bytes(b"damaged")
        job = prepare("download", dict(DEFAULTS, workers="1"), resume=self.out)
        self.assertNotIn("--output", job.argv)
        with patch("dataset_builder.history", return_value=first) as fetch:
            self.assertEqual(download.main(job.argv), 0)
        self.assertEqual([call.args[2] for call in fetch.call_args_list], ["BBBUSDT", "CCCUSDT"])
        self.assertIn("已校验复用", self.log.getvalue())
        self.assertEqual(self.report()["end_utc"], str(DAY))
        self.assertFalse((self.out / checkpoints.MANIFEST).exists())
        self.assertEqual(maintain.main([*self.args, "--offline"]), 0)
        with self.assertRaisesRegex(ValueError, "未完成"):
            download.main(job.argv)

    def test_cancel_and_resume_from_cached_month(self):
        cancel = Event()
        data = zipped(bar(START))
        def stop(cache, market, symbol, period, pool):
            save_cache(cache / market / symbol / f"{symbol}-1m-{period}.zip", data)
            cancel.set()
            return data
        with patch("public_data.archive", side_effect=stop), self.assertRaises(CancelledError):
            download.main([*self.args, "--symbols", "AAAUSDT", "--days", "2", "--end", "2025-01-02"],
                          cancel=cancel)
        self.assertTrue((self.out / checkpoints.MANIFEST).is_file())
        with checkpoints.exclusive(self.out), self.assertRaisesRegex(ValueError, "正在运行"):
            download.main(["--resume", str(self.out)])
        self.assertEqual(download.main(["--resume", str(self.out)]), 0)
        self.assertEqual(self.report()["symbols"][0]["rows"], 1)
