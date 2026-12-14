#!/bin/sh
# Linux 和 macOS 共用入口。允许从文件管理器、终端或包含空格的目录启动。
CDPATH=
cd -P "$(dirname "$0")" || exit 1

for py in python3 python /usr/bin/python3; do
    command -v "$py" >/dev/null 2>&1 || continue
    if "$py" -c 'import sys, tkinter; sys.exit(sys.version_info < (3, 10))' 2>/dev/null; then
        exec "$py" desktop.py
    fi
done

message='Qlib 数据助手需要 Python 3.10 或更高版本及匹配的 Tk。
Ubuntu / Debian 请安装 python3-tk。macOS 可使用包含 Tk 的 Python 安装包。'
printf '%s\n' "$message" >&2
if command -v zenity >/dev/null 2>&1; then
    zenity --error --title='Qlib 数据助手' --text="$message"
elif command -v kdialog >/dev/null 2>&1; then
    kdialog --error "$message"
elif [ -x /usr/bin/osascript ]; then
    /usr/bin/osascript -e 'display alert "Qlib 数据助手" message "请安装带 Tk 的 Python 3.10 或更高版本。"'
fi
exit 1
