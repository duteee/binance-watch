"""Package only the offline review executable and current local test evidence."""
import hashlib
import io
import json
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile

ROOT = Path(__file__).resolve().parents[1]
TARGET = ROOT / "bin/binance-risk-review-20261215.zip"
DOCS = ("RISK_REMODEL.md", "PAIRS_OPERATIONS.md", "ACCOUNT_RISK.md", "PAIR_VENUE.md")
EVIDENCE = ("account.png", "drills.png", "narrow.png", "browser-check.txt", "go-tests.jsonl", "race.txt")
GUIDE = """# 风控中心离线审阅版

解压到独立目录，在 Windows 上运行 bin/binance-review.exe。打开 http://127.0.0.1:8181/#risk ，退出时在终端按 Ctrl+C。

程序仅使用临时账本和合成仓位，不加载交易账户、生产配置或旧配对账本。已移除两项配对策略、组合验证和公开模拟入口。故障演练固定从双腿各 10 币的合成持仓开始，只检查减仓、回购、还款和原编号查单。

bin/review-evidence 存放本地自动化记录，SHA256SUMS.txt 可用于检查文件是否变化。仓库内技术说明的源码链接需在原工程中打开。本包不包含实盘服务或真实交易记录。
"""


def bundle():
    names = ["bin/binance-review.exe", "scripts/review_ui.py"]
    names += ["docs/" + name for name in DOCS]
    names += ["bin/review-evidence/" + name for name in EVIDENCE]
    files = {name: (ROOT / name).read_bytes() for name in names}
    files["打开说明.md"] = GUIDE.encode("utf-8")
    exe = files["bin/binance-review.exe"]
    for marker in (b"public-pairs", b"internal/pairs", b"/api/pairs/replay",
                   b"/api/pairs/validation", b"internal/hedge.(*Book).open", b"pair-live"):
        if marker in exe:
            raise RuntimeError("Rebuild the offline executable before packaging")
    for suffix, keyword in [("browser-check.txt", b"eight exit-only drills OK"), ("race.txt", b"internal/hedge")]:
        data = files["bin/review-evidence/" + suffix]
        if keyword not in data or b"FAIL" in data:
            raise RuntimeError("Refresh " + suffix)
    events = [json.loads(s) for s in files["bin/review-evidence/go-tests.jsonl"].decode("utf-8-sig").splitlines()]
    if any(e["Action"] == "fail" for e in events) or not any(
        e.get("Test") == "TestRetiredNoFreshEntries" and e["Action"] == "pass" for e in events
    ):
        raise RuntimeError("Refresh Go test results")
    files["SHA256SUMS.txt"] = "".join(
        f"{hashlib.sha256(data).hexdigest()}  {name}\n" for name, data in sorted(files.items())
    ).encode("utf-8")
    result = io.BytesIO()
    with ZipFile(result, "w", compression=ZIP_DEFLATED, compresslevel=7) as z:
        for name, data in files.items():
            z.writestr(name, data)
    with ZipFile(result) as z:
        if z.testzip() or any(z.read(name) != data for name, data in files.items()):
            raise RuntimeError("Review archive verification failed")
    if TARGET.resolve().parent != ROOT / "bin" or TARGET.is_symlink():
        raise RuntimeError("Unexpected review output path")
    TARGET.write_bytes(result.getvalue())
    print(TARGET.name, len(files), "files", hashlib.sha256(TARGET.read_bytes()).hexdigest())


if __name__ == "__main__":
    bundle()
