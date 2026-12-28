import errno
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import checkpoints
from dataset_files import writer


class DatasetWriterTests(unittest.TestCase):
    def test_lock_io_failure_does_not_retry_as_contention(self):
        lock = "msvcrt.locking" if os.name == "nt" else "fcntl.flock"
        with TemporaryDirectory() as tmp, patch(lock, side_effect=OSError(errno.EIO, "I/O error")):
            with self.assertRaises(OSError) as caught, writer(Path(tmp)):
                self.fail("写入锁失败后仍在继续")
            self.assertEqual(caught.exception.errno, errno.EIO)

    def test_process_exit_releases_writer(self):
        script = """
import os, sys
from pathlib import Path
from dataset_files import writer
with writer(Path(sys.argv[1])):
    os._exit(17)
"""
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            proc = subprocess.run([sys.executable, "-c", script, tmp], timeout=10,
                                  cwd=Path(__file__).resolve().parent, check=False)
            self.assertEqual(proc.returncode, 17)
            with writer(root, require_empty=True):
                with self.assertRaisesRegex(ValueError, "正在运行"), checkpoints.exclusive(root):
                    self.fail("续传和维护同时取得了锁")
            with writer(root):
                pass

    def test_new_build_leaves_foreign_directory_untouched(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            foreign = root / "file"
            foreign.write_bytes(b"existing")
            with self.assertRaisesRegex(ValueError, "非空"), writer(root, require_empty=True):
                self.fail("误选非空目录")
            self.assertEqual(list(root.iterdir()), [foreign])
            self.assertEqual(foreign.read_bytes(), b"existing")
