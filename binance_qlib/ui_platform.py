"""桌面系统差异。此模块无需 Tk 或图形会话即可导入。"""

import os
from pathlib import Path
import shutil
import subprocess
import sys


def choose_font(families, default):
    """优先使用本机中文字体，未安装时交给 Tk 使用系统字体。"""
    preferred = {
        "win32": ("Microsoft YaHei UI", "Microsoft YaHei"),
        "darwin": ("PingFang SC", "Hiragino Sans GB", "Heiti SC"),
    }.get(sys.platform, ())
    candidates = preferred + ("Noto Sans CJK SC", "Noto Sans SC", "Source Han Sans SC",
                              "WenQuanYi Micro Hei", "WenQuanYi Zen Hei")
    available = {name.casefold(): name for name in families}
    return next((available[name.casefold()] for name in candidates if name.casefold() in available), default)


def reveal_folder(path: Path):
    """由桌面环境打开目录。部分 xdg-open 实现会等待文件管理器退出。"""
    target = str(path.resolve())
    if sys.platform == "win32":
        os.startfile(target)
        return
    if sys.platform == "darwin":
        command = ["/usr/bin/open"]
    elif opener := shutil.which("xdg-open"):
        command = [opener]
    elif gio := shutil.which("gio"):
        command = [gio, "open"]
    else:
        raise OSError(f"未找到 xdg-open 或 gio，请在文件管理器中打开以下目录。\n{target}")
    try:
        subprocess.run([*command, target], check=True, stdin=subprocess.DEVNULL,
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    except (OSError, subprocess.CalledProcessError) as exc:
        raise OSError(f"无法启动文件管理器，请手动打开以下目录。\n{target}") from exc
