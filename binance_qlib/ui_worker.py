"""数据助手的独立任务与定时进程。窗口只提交、读取状态或请求停止。"""

from datetime import datetime
import json
import os
from pathlib import Path
import subprocess
import sys
from threading import Thread
import time
from uuid import uuid4

from dataset_files import WriterBusy, writer
from maintain import BEIJING, next_run
from quality import atomic_write
from ui_jobs import Job, SETTINGS, execute, load_settings, prepare


ROOT = SETTINGS.parent / ".ui-worker"


def read(path):
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}


def write(path, value):
    data = json.dumps(value, ensure_ascii=False).encode()
    # Windows 上窗口短暂读取状态文件时，替换可能遇到共享冲突。
    for attempt in range(6):
        try:
            return atomic_write(path, data)
        except PermissionError:
            if attempt == 5:
                raise
            time.sleep(0.05)


def job_from(state):
    return Job(state["mode"], state["argv"], Path(state["dataset"]), state["preview"])


class Slot:
    """一个助手目录同时最多运行一项维护任务和一个定时器。"""

    def __init__(self, name, root=ROOT):
        self.path = root / name
        self.state = self.path / "state.json"
        self.log = self.path / "progress.jsonl"
        self.stop = self.path / "stop.json"
        self.seen = self.path / "seen.json"
        self.guard = self.path / "launch"

    def status(self):
        state = read(self.state)
        if not state or "code" in state:
            return state
        if not state.get("started") and time.time() - state["created"] < 30:
            return state
        # 进程退出会释放文件锁。无需根据可能复用的 PID 杀进程。
        try:
            with writer(self.path):
                latest = read(self.state)
                if latest.get("id") == state["id"] and "code" not in latest:
                    return dict(latest, code=1, interrupted=True)
                return latest
        except ValueError:
            return state

    def start(self, job, due=None):
        self.guard.mkdir(parents=True, exist_ok=True)
        with writer(self.guard):
            prev = self.status()
            if prev and "code" not in prev:
                raise WriterBusy("已有后台任务正在运行。")
            token = uuid4().hex
            state = dict(id=token, created=time.time(), mode=job.mode, argv=job.argv,
                         dataset=str(job.dataset), preview=job.preview)
            if due:
                state["due"] = due.isoformat()
            write(self.state, state)
            options = ({"creationflags": subprocess.CREATE_NO_WINDOW | subprocess.CREATE_NEW_PROCESS_GROUP}
                       if os.name == "nt" else {"start_new_session": True})
            try:
                # 不传代理、证书或用户输入给 shell，工作进程独立于窗口与终端。
                proc = subprocess.Popen([sys.executable, str(Path(__file__).resolve()), str(self.path), token],
                                        stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                        stderr=subprocess.DEVNULL, **options)
            except OSError:
                write(self.state, dict(state, code=1))
                raise
            Thread(target=proc.wait, daemon=True).start()
            return state

    def cancel(self, token):
        with writer(self.guard):
            if read(self.state).get("id") == token:
                write(self.stop, token)

    def run(self, token):
        # 上一个任务可能刚写完退出码，仍在释放文件锁。
        for attempt in range(10):
            try:
                return self._run(token)
            except ValueError:
                if attempt == 9:
                    raise
                time.sleep(0.05)

    def _run(self, token):
        with writer(self.path):
            state = read(self.state)
            if state.get("id") != token or "code" in state:
                return
            state["started"] = True
            code = 1
            try:
                with self.log.open("w", encoding="utf-8", buffering=1) as stream:
                    write(self.state, state)
                    cancel = StopRequest(self.stop, token)
                    messages = Progress(stream)
                    if "due" in state:
                        self.schedule(state, cancel, messages)
                        code = 0
                    elif cancel.is_set():
                        code = -1
                    else:
                        execute(job_from(state), messages, cancel)
                        code = messages.code
            except Exception as exc:
                state["error"] = str(exc)
            finally:
                write(self.state, dict(state, code=code))

    def progress(self, offset, limit=100):
        lines = []
        with self.log.open("rb") as stream:
            stream.seek(offset)
            for _ in range(limit):
                line = stream.readline()
                if not line.endswith(b"\n"):
                    return lines, offset, True
                lines.append(json.loads(line))
                offset = stream.tell()
        return lines, offset, False

    def schedule(self, state, cancel, messages):
        jobs = Slot("job", self.path.parent)
        due = datetime.fromisoformat(state["due"])
        while not cancel.wait(min(30, max(0, due.timestamp() - time.time()))):
            if due.timestamp() > time.time():
                continue
            active = jobs.status()
            if active and "code" not in active:
                if cancel.wait(2):
                    break
                continue
            try:
                # 固定数据集和并发度，网络设置沿用最近保存的值。
                original = job_from(state)
                values = load_settings(self.path.parent.parent / SETTINGS.name)
                values.update(dataset=str(original.dataset),
                              cache=original.argv[original.argv.index("--cache") + 1],
                              workers=original.argv[original.argv.index("--workers") + 1])
                job = prepare("update", values)
                if cancel.is_set():
                    break
                jobs.start(job)
                state.pop("error", None)
            except WriterBusy:
                # A manual job can claim the slot after the status check.
                if cancel.wait(2):
                    break
                continue
            except (ValueError, OSError) as exc:
                state["error"] = str(exc)
                messages.put(("log", str(exc)))
            due = next_run(datetime.now(BEIJING), due.time())
            state["due"] = due.isoformat()
            write(self.state, state)


class StopRequest:
    def __init__(self, path, token):
        self.path, self.token = path, token

    def is_set(self):
        return read(self.path) == self.token

    def wait(self, delay):
        end = time.monotonic() + delay
        while not self.is_set():
            remaining = end - time.monotonic()
            if remaining <= 0:
                return False
            time.sleep(min(remaining, 0.5))
        return True


class Progress:
    def __init__(self, stream):
        self.stream = stream
        self.code = 1

    def put(self, event):
        kind, data = event
        if kind == "done":
            self.code = data
        else:
            self.stream.write(json.dumps(data, ensure_ascii=False) + "\n")


if __name__ == "__main__":
    directory = Path(sys.argv[1])
    Slot(directory.name, directory.parent).run(sys.argv[2])
