import os
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from ui_jobs import DEFAULTS, folder, load_settings, save_settings
from ui_platform import choose_font, reveal_folder


class PlatformTests(unittest.TestCase):
    def setUp(self):
        work = TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.path = Path(work.name).resolve() / "本地 数据 & 报告"
        self.path.mkdir()

    def test_local_fonts_and_fallback(self):
        fonts = ["Microsoft YaHei UI", "PingFang SC", "Noto Sans CJK SC"]
        for platform, expected in zip(("win32", "darwin", "linux"), fonts):
            with self.subTest(platform=platform), patch("ui_platform.sys.platform", platform):
                self.assertEqual(choose_font(fonts, "Default"), expected)
                self.assertEqual(choose_font([], "Default"), "Default")

    def test_folder_paths(self):
        self.assertEqual(folder("~/数据", "目录"), (Path.home() / "数据").resolve())
        foreign = "/home/test/output" if os.name == "nt" else r"D:\test\output"
        config = self.path / "settings.json"
        save_settings(dict(DEFAULTS, output=foreign, cache="~/数据", dataset=foreign, days="7"), config)
        saved = load_settings(config)
        self.assertEqual(saved["output"], DEFAULTS["output"])
        self.assertEqual(saved["dataset"], "")
        self.assertEqual(saved["cache"], "~/数据")
        self.assertEqual(saved["days"], "7")

    def test_windows_opener(self):
        with patch("ui_platform.sys.platform", "win32"), patch("ui_platform.os.startfile", create=True) as start:
            reveal_folder(self.path)
            start.assert_called_once_with(str(self.path))

    def test_unix_opener_paths_are_single_arguments(self):
        for platform, tools, command in (
            ("darwin", {}, ["/usr/bin/open"]),
            ("linux", {"xdg-open": "/usr/bin/xdg-open"}, ["/usr/bin/xdg-open"]),
            ("linux", {"gio": "/usr/bin/gio"}, ["/usr/bin/gio", "open"]),
        ):
            with self.subTest(command=command), patch("ui_platform.sys.platform", platform), \
                    patch("ui_platform.shutil.which", side_effect=tools.get), patch("ui_platform.subprocess.run") as run:
                reveal_folder(self.path)
                self.assertEqual(run.call_args.args[0], [*command, str(self.path)])
                self.assertFalse(run.call_args.kwargs.get("shell"))
                self.assertTrue(run.call_args.kwargs["check"])

    def test_unavailable_file_manager_reports_path(self):
        with patch("ui_platform.sys.platform", "linux"), patch("ui_platform.shutil.which", return_value=None):
            with self.assertRaisesRegex(OSError, self.path.name):
                reveal_folder(self.path)
        with patch("ui_platform.sys.platform", "darwin"), \
                patch("ui_platform.subprocess.run", side_effect=subprocess.CalledProcessError(1, "open")):
            with self.assertRaisesRegex(OSError, self.path.name):
                reveal_folder(self.path)


class TkTests(unittest.TestCase):
    def test_navigation_and_dialogs(self):
        try:
            import tkinter as tk
        except ImportError:
            self.skipTest("未安装 Tk")
        if os.name == "posix" and not os.environ.get("DISPLAY") and os.uname().sysname != "Darwin":
            self.skipTest("没有图形会话")
        from desktop import Assistant, PAGES, report_window

        root = tk.Tk()
        self.addCleanup(root.destroy)
        callback_errors = []
        root.report_callback_exception = lambda kind, value, trace: callback_errors.append(str(value))
        root.withdraw()
        worker_dir = TemporaryDirectory()
        self.addCleanup(worker_dir.cleanup)
        from ui_worker import Slot
        with patch("desktop.load_settings", return_value=DEFAULTS), \
                patch("desktop.Slot", side_effect=lambda name: Slot(name, Path(worker_dir.name))):
            app = Assistant(root)
        for page, (_, _, action) in PAGES.items():
            app.show(page)
            root.update_idletasks()
            self.assertEqual(app.go["text"], action)
            self.assertGreater(app.go.winfo_reqwidth(), 35)
            app.disable(app.form)
            self.assertTrue(app.go.instate(["disabled"]))
        app.show("download")
        app.proxy_btn.invoke()
        proxy_dialog, = [w for w in root.winfo_children() if isinstance(w, tk.Toplevel)]
        self.assertEqual(proxy_dialog.title(), "网络代理")
        body = proxy_dialog.winfo_children()[0]
        field, = [w for w in body.winfo_children() if isinstance(w, tk.Entry)]
        field.insert(0, "socks5://127.0.0.1:1080")
        with patch("desktop.save_settings") as save, patch("desktop.create_tls_context") as validate, \
                patch("desktop.filedialog.askopenfilename", return_value="local-test-ca.pem"):
            row = next(w for w in body.winfo_children() if isinstance(w, tk.Frame))
            next(w for w in row.winfo_children() if w.winfo_class() == "TButton").invoke()
            next(w for w in body.winfo_children() if w.winfo_class() == "TButton" and w["text"] == "保存").invoke()
        validate.assert_called_once_with("local-test-ca.pem")
        self.assertEqual(save.call_args.args[0]["ca_file"], "local-test-ca.pem")
        self.assertEqual(save.call_args.args[0]["proxy"], "socks5://127.0.0.1:1080")
        self.assertIn("已指定", app.proxy_btn["text"])
        with TemporaryDirectory() as tmp, patch("desktop.save_settings"), patch("ui_worker.subprocess.Popen"):
            (Path(tmp) / "report.json").write_text("{}")
            app.v["dataset"].set(tmp)
            app.toggle_schedule()
            self.assertEqual(app.plans.status()["id"], app.schedule["id"])
            app.show("update")
            app.start()
            self.assertEqual(app.job.mode, "update")
            self.assertTrue(app.proxy_btn.instate(["disabled"]))
            app.finish(0)
            app.toggle_schedule()
        app.show("download")
        app.advanced()
        advanced, = [w for w in root.winfo_children() if isinstance(w, tk.Toplevel)]
        body = advanced.winfo_children()[0]
        fields = [w for w in body.winfo_children() if isinstance(w, tk.Entry)]
        fields[1].insert(0, "2020-01-01")
        fields[2].insert(0, "2025-12-31")
        next(w for w in body.winfo_children() if isinstance(w, tk.Checkbutton)).invoke()
        self.assertEqual(fields[-1].cget("state"), "disabled")
        with patch("desktop.save_settings"):
            next(w for w in body.winfo_children() if w.winfo_class() == "TButton" and w["text"] == "确定").invoke()
        self.assertEqual(app.v["days"].get(), "自定义日期")
        self.assertEqual(app.v["include_delisted"].get(), "1")
        self.assertEqual(app.v["start"].get(), "2020-01-01")
        with TemporaryDirectory() as tmp, patch("desktop.save_settings"), patch("ui_worker.subprocess.Popen"), \
                patch.object(app.jobs, "status", return_value={}), \
                patch("desktop.filedialog.askdirectory", return_value=tmp):
            (Path(tmp) / ".download.json").write_text("{}")
            app.resume()
            self.assertIn("--resume", app.job.argv)
            self.assertNotIn("--start", app.job.argv)
            app.finish(-1)
        app.advanced()
        report_window(root, Path("report.json"), {"symbols": []})
        root.update_idletasks()
        dialogs = [w for w in root.winfo_children() if isinstance(w, tk.Toplevel)]
        self.assertEqual(len(dialogs), 2)
        self.assertEqual(callback_errors, [])
