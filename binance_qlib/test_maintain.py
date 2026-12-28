from contextlib import redirect_stdout
from datetime import date, datetime, time, timedelta, timezone
import io
import json
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import download
import maintain
import qlib_bin
from quality import coverage
from test_download import bar, START


class QualityTests(unittest.TestCase):
    def test_listing_and_gaps(self):
        dates = qlib_bin.calendar_minutes(date(2026, 9, 15), date(2026, 12, 13))
        origin = qlib_bin.day_start(date(2026, 9, 15))
        present = bytearray(59595) + bytearray([1]) * 70005
        onboard = int(datetime(2026, 10, 26, 9, 15, tzinfo=timezone.utc).timestamp() * 1000)
        item = coverage("ABBVUSDT", dates, present, origin, onboard)
        self.assertEqual(item["status"], "complete")
        self.assertEqual(item["expected_minutes"], 70005)
        self.assertEqual(item["pre_listing_minutes"], 59595)
        self.assertEqual(item["missing_minutes"], 0)
        unknown = coverage("ABBVUSDT", dates, present, origin)
        self.assertEqual(unknown["status"], "unverified")
        self.assertEqual(unknown["unverified_minutes"], 59595)
        present[59595] = present[60000] = present[60001] = present[-1] = 0
        item = coverage("ABBVUSDT", dates, present, origin, onboard)
        self.assertEqual(item["status"], "gaps")
        self.assertEqual(item["missing_minutes"], 4)
        self.assertEqual([(g["kind"], g["minutes"]) for g in item["gaps"]],
                         [("leading", 1), ("internal", 2), ("trailing", 1)])

    def test_not_listed_and_missing_file_are_different(self):
        future = coverage("AAAUSDT", ["t"], bytearray(1), START, (START + 1) * 60000)
        self.assertEqual(future["status"], "not_listed")
        empty = coverage("AAAUSDT", ["t"], bytearray(1), START, START * 60000)
        self.assertEqual(empty["status"], "empty")
        self.assertEqual(empty["missing_minutes"], 1)

    def test_existing_data_before_listing_still_fails_audit(self):
        with self.assertRaisesRegex(ValueError, "数据早于目录中的上线时间"):
            coverage("AAAUSDT", ["t0", "t1"], bytearray([1, 1]), START, (START + 1) * 60_000)

    def test_next_beijing_run(self):
        t = datetime(2026, 12, 14, 17, 49, tzinfo=timezone.utc)
        due = maintain.next_run(t, time(20))
        self.assertEqual(due.isoformat(), "2026-12-15T20:00:00+08:00")
        self.assertEqual(maintain.next_run(due + timedelta(minutes=1), time(20)), due + timedelta(days=1))


class MaintenanceTests(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "测试数据"
        self.args = ["--output", str(self.root), "--cache", str(Path(tmp.name) / "cache")]
        self.update = [*self.args, "--update", "--end", "2025-01-02"]
        out = redirect_stdout(io.StringIO())
        out.__enter__()
        self.addCleanup(out.__exit__, None, None, None)

    def build(self, days=1, skip=()):
        rows = (bar(START + i) for i in range(1440 * days) if i not in skip)
        with patch("dataset_builder.history", return_value=rows):
            return download.main([*self.args, "--symbols", "AAAUSDT", "--days", str(days),
                                  "--end", f"2025-01-{days:02d}", "--strict"])

    def test_update_only_new_day_and_idempotence(self):
        self.assertEqual(self.build(), 0)
        old = self.root / "features/aaausdt/close.1min.bin"
        prefix = old.read_bytes()
        with patch("dataset_builder.history", return_value=[bar(START + 1440 + i) for i in range(1440)]) as fetch:
            self.assertEqual(maintain.main([*self.update, "--proxy", "127.0.0.1:8123"]), 0)
            self.assertEqual(fetch.call_args.args[4]._proxy.netloc, "127.0.0.1:8123")
            self.assertEqual(list(fetch.call_args.args[3]), ["2025-01-02"])
            self.assertEqual(maintain.main(self.update), 0)
            fetch.assert_called_once()
        self.assertTrue(old.read_bytes().startswith(prefix))
        self.assertEqual(maintain.main([*self.args, "--offline"]), 0)
        item = json.loads((self.root / "audit.json").read_text(encoding="utf-8"))["symbols"][0]
        self.assertEqual(item["rows"], 2880)
        self.assertTrue(item["hash_verified"])

    def test_failed_update_preserves_data(self):
        self.build()
        before = (self.root / "report.json").read_bytes()
        with patch("dataset_builder.history", return_value=[bar(START + 1440)]):
            self.assertEqual(maintain.main(self.update), 2)
        with patch("dataset_builder.history", side_effect=OSError("network down")):
            self.assertEqual(maintain.main(self.update), 1)
        self.assertEqual(before, (self.root / "report.json").read_bytes())
        self.assertTrue((self.root / "last_failed_update.json").is_file())
        self.assertEqual(maintain.main([*self.args, "--offline"]), 0)

    def test_detects_changed_binary_and_invalid_calendar(self):
        self.build()
        price = self.root / "features/aaausdt/open.1min.bin"
        price.write_bytes(price.read_bytes()[:-4])
        self.assertEqual(maintain.main([*self.args, "--offline"]), 1)
        calendar = self.root / "calendars/1min.txt"
        calendar.write_text("2025-01-01 00:00:00\n", encoding="ascii")
        with self.assertRaisesRegex(ValueError, "日历"):
            maintain.main([*self.args, "--offline"])

    def test_legacy_report_and_strict_quality(self):
        self.assertEqual(self.build(skip={300, 301}), 2)
        path = self.root / "report.json"
        report = json.loads(path.read_text(encoding="utf-8"))
        del report["symbols"][0]["sha256"]
        path.write_text(json.dumps(report), encoding="utf-8")
        self.assertEqual(maintain.main([*self.args, "--offline"]), 2)
        lines = (self.root / "gaps.csv").read_text(encoding="utf-8-sig").splitlines()
        self.assertEqual(lines[1], "AAAUSDT,internal,2025-01-01 05:00:00,2025-01-01 05:01:00,2,,,")

    def test_only_gaps_are_queried(self):
        self.build(skip={12, 13, 14})
        with patch("maintain.public_minutes", return_value=[bar(START + 12)]) as source:
            self.assertEqual(maintain.main([*self.args, "--verify-gaps", "--proxy", "localhost:8888"]), 2)
        self.assertEqual(source.call_count, 1)
        self.assertEqual(source.call_args.args, ("spot", "AAAUSDT", START + 12, START + 15))
        self.assertEqual(source.call_args.kwargs["pool"]._proxy.netloc, "localhost:8888")
        result = json.loads((self.root / "audit.json").read_text(encoding="utf-8"))
        gap = result["symbols"][0]["gaps"][0]
        self.assertEqual((gap["found_at_source"], gap["absent_at_source"]), (1, 2))

    def test_schedule_dry_run_has_no_side_effects(self):
        self.build()
        with patch("maintain.exchange_info") as lookup, patch("maintain.update") as update:
            self.assertEqual(maintain.main([*self.args, "--update", "--daily-at", "20:00", "--dry-run"]), 0)
        lookup.assert_not_called()
        update.assert_not_called()
        self.assertFalse((self.root / ".maintenance.lock").exists())

    def test_rollback_when_publication_fails(self):
        self.build()
        before = {p: p.read_bytes() for p in self.root.rglob("*") if p.is_file()}
        replace = os.replace
        def fail_report(source, target):
            if Path(target) == self.root / "report.json" and Path(source).parent.name == "new":
                raise PermissionError("test")
            replace(source, target)
        with patch("dataset_builder.history", return_value=[bar(START + 1440 + i) for i in range(1440)]):
            with patch("dataset_files.os.replace", side_effect=fail_report), self.assertRaises(PermissionError):
                maintain.main(self.update)
        self.assertEqual(before, {p: p.read_bytes() for p in self.root.rglob("*") if p.is_file()})


if __name__ == "__main__":
    unittest.main()
