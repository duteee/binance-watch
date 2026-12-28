"""数据集的单写入者约束和增量发布。"""

from contextlib import contextmanager
import errno
import os
import shutil


class WriterBusy(ValueError):
    """Another process currently owns the writer lock."""


@contextmanager
def writer(root, *, require_empty=False):
    """文件描述符关闭时自动解锁。保留空文件可避免并发进程锁住不同的文件。"""
    lock = root / ".dataset.lock"
    if lock.is_symlink():
        raise ValueError(f"拒绝写入链接路径 {lock}")
    if (root / ".maintenance.lock").exists():
        raise ValueError("发现旧版维护锁，请先确认旧任务已退出")

    def check_empty():
        if require_empty and any(path != lock for path in root.iterdir()):
            raise ValueError(f"输出目录非空，请使用新目录，或用 --resume 继续未完成任务 {root}")

    # 不在误选的非空目录中留下文件，取得锁后还需排除并发创建。
    check_empty()
    with lock.open("a+b") as handle:
        try:
            if os.name == "nt":
                import msvcrt
                handle.seek(0)
                msvcrt.locking(handle.fileno(), msvcrt.LK_NBLCK, 1)
            else:
                import fcntl
                fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            if exc.errno not in (errno.EACCES, errno.EAGAIN, errno.EWOULDBLOCK, errno.EDEADLK):
                raise
            raise WriterBusy("该目录已有写入任务正在运行") from exc
        check_empty()
        yield


def publish(root, stage, backup):
    """逐文件替换，只触及本次生成的文件。报告最后提交，失败时回滚。"""
    files = [path.relative_to(stage) for path in stage.rglob("*") if path.is_file()]
    files.sort(key=lambda f: f.name == "report.json")
    changed = []
    backup.mkdir()
    try:
        for relative in files:
            dest = root / relative
            if not dest.resolve().is_relative_to(root) or dest.is_symlink():
                raise ValueError(f"拒绝写入链接路径 {dest}")
            dest.parent.mkdir(parents=True, exist_ok=True)
            old = None
            if dest.exists():
                if not dest.is_file():
                    raise ValueError(f"目标不是文件 {dest}")
                old = backup / relative
                old.parent.mkdir(parents=True, exist_ok=True)
                os.replace(dest, old)
            changed.append((dest, old))
            os.replace(stage / relative, dest)
    except BaseException:
        for dest, old in reversed(changed):
            if old is not None:
                os.replace(old, dest)
            else:
                dest.unlink(missing_ok=True)
        if backup.resolve().parent == stage.resolve().parent and backup.name == "backup":
            shutil.rmtree(backup)
        raise
