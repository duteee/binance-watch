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
        root.withdraw()
        with patch("desktop.load_settings", return_value=DEFAULTS):
            app = Assistant(root)
        for page, (_, _, action) in PAGES.items():
            app.show(page)
            root.update_idletasks()
            self.assertEqual(app.go["text"], action)
            self.assertGreater(app.go.winfo_reqwidth(), 35)
            app.disable(app.form)
            self.assertTrue(app.go.instate(["disabled"]))
        app.show("download")
        app.advanced()
        report_window(root, Path("report.json"), {"symbols": []})
        root.update_idletasks()
        dialogs = [w for w in root.winfo_children() if isinstance(w, tk.Toplevel)]
        self.assertEqual(len(dialogs), 2)
