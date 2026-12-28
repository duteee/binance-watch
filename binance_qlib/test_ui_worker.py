from datetime import datetime, timedelta
from io import StringIO
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import time
import unittest
from unittest.mock import Mock, patch

from maintain import BEIJING
from public_data import save_cache
from test_download import START, bar, zipped
from ui_jobs import DEFAULTS, SETTINGS, prepare, save_settings
from ui_worker import Progress, Slot, WriterBusy, write


class WorkerTests(unittest.TestCase):
    def setUp(self):
        work = TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.root = Path(work.name)
        self.worker = self.root / ".ui-worker"
        self.job = Slot("job", self.worker)
        self.plan = Slot("schedule", self.worker)
        self.settings = dict(DEFAULTS, dataset=str(self.root), cache=str(self.root / "cache"))
        (self.root / "report.json").write_text("{}")

    def wait_for(self, slot, field):
        until = time.monotonic() + 15
        while time.monotonic() < until:
            state = slot.status()
            if field in state:
                return state
            time.sleep(0.05)
        self.fail(f"等待 {field} 超时 {slot.status()}")

    def test_offline_task_finishes_after_launcher_exits(self):
        data = zipped(*[bar(START + i) for i in range(1440)])
        save_cache(self.root / "cache/futures/AAAUSDT/AAAUSDT-1m-2025-01-01.zip", data)
        script = """
from pathlib import Path
import sys
from ui_jobs import prepare, DEFAULTS
from ui_worker import Slot
root = Path(sys.argv[1])
job = prepare("convert", dict(DEFAULTS, cache=str(root / "cache"), output=str(root / "out")))
Slot("job", root / ".ui-worker").start(job)
"""
        subprocess.run([sys.executable, "-c", script, str(self.root)], check=True,
                       cwd=Path(__file__).parent, timeout=10)
        state = self.wait_for(self.job, "code")
        lines, _, _ = self.job.progress(0)
        self.assertEqual(state["code"], 0, lines)
        self.assertTrue((Path(state["dataset"]) / "report.json").is_file())
        self.assertTrue(any("[1/1]" in line for line in lines))

    def test_schedule_survives_window_and_can_be_stopped_by_new_instance(self):
        job = prepare("update", self.settings)
        due = datetime.now(BEIJING) + timedelta(hours=2)
        state = self.plan.start(job, due)
        new_window = Slot("schedule", self.worker)
        try:
            self.wait_for(new_window, "started")
            with self.assertRaises(ValueError):
                new_window.start(job, due)
            new_window.cancel("stale-window")
            self.assertEqual(new_window.status()["due"], due.isoformat())
        finally:
            new_window.cancel(state["id"])
            self.assertEqual(self.wait_for(new_window, "code")["code"], 0)
        self.assertEqual(self.job.status(), {})

    def test_scheduler_waits_for_busy_worker_and_uses_latest_network_settings(self):
        job = prepare("update", self.settings)
        due = datetime.now(BEIJING) - timedelta(minutes=1)
        self.plan.path.mkdir(parents=True)
        save_settings(dict(self.settings, proxy="localhost:8081", ca_file="new-ca.pem",
                           dataset=""), self.root / SETTINGS.name)
        state = dict(id="plan", mode="update", dataset=str(job.dataset), argv=job.argv,
                     preview=False, due=due.isoformat())
        cancel = Mock()
        cancel.wait.side_effect = [False, False, False, False, False, True]
        cancel.is_set.return_value = False
        with patch.object(Slot, "status", side_effect=[{"id": "busy"}, {}, {}]), \
                patch.object(Slot, "start", side_effect=[WriterBusy(), {}]) as start:
            self.plan.schedule(state, cancel, Progress(StringIO()))
        self.assertEqual(start.call_count, 2)
        launched = start.call_args.args[0]
        self.assertEqual(launched.dataset, job.dataset)
        args = launched.argv
        self.assertEqual(args[args.index("--proxy") + 1], "http://localhost:8081")
        self.assertEqual(args[args.index("--ca-file") + 1], "new-ca.pem")
        self.assertGreater(datetime.fromisoformat(state["due"]), datetime.now(BEIJING))

    def test_abandoned_job_is_detected_without_probing_a_pid(self):
        self.job.path.mkdir(parents=True)
        write(self.job.state, dict(id="lost", started=True))
        self.assertTrue(self.job.status()["interrupted"])
