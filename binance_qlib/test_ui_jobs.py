import json
from pathlib import Path
from queue import Queue
from tempfile import TemporaryDirectory
from threading import Event
import unittest
from unittest.mock import patch

from public_data import save_cache
from test_download import START, bar, zipped
from ui_jobs import DEFAULTS, execute, load_settings, prepare, save_settings


class DesktopTests(unittest.TestCase):
    def setUp(self):
        work = TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.cache = self.root / "历史 缓存"
        self.fields = dict(DEFAULTS, cache=str(self.cache), output=str(self.root / "结果"))

    def sample(self):
        data = zipped(*[bar(START + i) for i in range(1440)])
        save_cache(self.cache / "futures/AAAUSDT/AAAUSDT-1m-2025-01-01.zip", data)

    def launch(self, job, cancel=None):
        messages = Queue()
        with patch("public_data.get", side_effect=AssertionError("unexpected network")):
            execute(job, messages, cancel or Event())
        lines = []
        while not messages.empty():
            event, value = messages.get_nowait()
            if event == "done":
                return value, lines
            lines.append(value)
        self.fail("任务未结束")

    def test_preview_and_options(self):
        self.fields.update(symbols="aaausdt，BBBUSDT", end="2025-01-01")
        job = prepare("download", self.fields, preview=True)
        self.assertIn("AAAUSDT", job.argv)
        self.assertIn("BBBUSDT", job.argv)
        self.assertNotIn("--max-volume", job.argv)
        code, lines = self.launch(job)
        self.assertEqual(code, 0)
        self.assertTrue(any("2 个交易对" in line for line in lines))
        self.assertFalse(job.dataset.exists())

    def test_convert_check_update_preview_and_report(self):
        self.sample()
        job = prepare("convert", self.fields)
        code, lines = self.launch(job)
        self.assertEqual(code, 0)
        self.assertTrue(any("[1/1]" in line for line in lines))
        self.fields.update(dataset=str(job.dataset), check="仅检查本地文件")
        self.assertEqual(self.launch(prepare("audit", self.fields))[0], 0)
        report = json.loads((job.dataset / "audit.json").read_text(encoding="utf-8"))
        self.assertEqual(report["symbols"][0]["rows"], 1440)
        self.assertEqual(self.launch(prepare("update", self.fields, preview=True))[0], 0)
        self.assertFalse((job.dataset / ".maintenance.lock").exists())

    def test_validation_and_settings(self):
        for name, value in [("days", "0"), ("workers", "33"), ("max", "-1"), ("end", "2025-02-30")]:
            with self.assertRaises(ValueError):
                prepare("download", dict(self.fields, **{name: value}))
        with self.assertRaises(ValueError):
            prepare("update", self.fields)
        settings = self.root / "settings.json"
        save_settings(self.fields, settings)
        self.assertEqual(load_settings(settings), self.fields)
        settings.write_text("bad", encoding="utf-8")
        self.assertEqual(load_settings(settings), DEFAULTS)

    def test_stop_preserves_cache(self):
        self.sample()
        cancel = Event()
        cancel.set()
        job = prepare("convert", self.fields)
        self.assertEqual(self.launch(job, cancel)[0], -1)
        self.assertFalse((job.dataset / "report.json").exists())
        self.assertTrue(any(self.cache.rglob("*.zip")))
