#!/bin/sh
# Finder 启动时也能找到常见的 Python 安装位置。
PATH="/Library/Frameworks/Python.framework/Versions/Current/bin:/opt/homebrew/bin:/usr/local/bin:$PATH"
export PATH
exec /bin/sh "$(dirname "$0")/启动数据助手.sh"
