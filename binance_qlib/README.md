# 币安公开分钟行情 → Qlib

独立的历史数据工具。下载和转换只需 Python 3.10 或更高版本的标准库。无需 API 密钥，不启动 Go 或前端服务，也不读取项目的运行配置。

## 用桌面窗口操作

Windows、Linux 和 macOS 共用同一个窗口。将整个 `binance_qlib` 文件夹解压或复制到可写位置，保留其中的 Python 文件和启动器。需要带 Tk 的 Python 3.10 或更高版本。

| 系统 | 启动方式 |
| --- | --- |
| Windows | 双击 [启动数据助手.cmd](启动数据助手.cmd)，系统需要能找到 `pythonw.exe` |
| Linux 桌面 | 在文件管理器里右键 [启动数据助手.sh](启动数据助手.sh)，选择「作为程序运行」。如果没有该选项，先在文件属性的权限页允许执行 |
| macOS | 在 Finder 中双击 [启动数据助手.command](启动数据助手.command)，请保留同目录的 `.sh` 文件 |

Linux 和 macOS 在本目录也可运行 `python3 desktop.py`。如果复制后丢失了执行权限，在本目录执行一次 `chmod +x 启动数据助手.sh 启动数据助手.command` 即可。

- Ubuntu / Debian 上若缺少 Tk，可安装 `python3-tk`。中文显示为方框时可安装 `fonts-noto-cjk`。窗口需要图形桌面，纯终端服务器可继续使用下面的命令行工具。
- macOS 可使用带 Tk 的 Python 安装包。启动器会检查 Python 官方安装位置及常用的 Homebrew 路径。
- 更换电脑后，请在「浏览」中重新选择本地目录。Linux 和 macOS 的路径栏也支持以 `~/` 开头的路径。定时更新始终使用北京时间。

### 窗口操作

| 想做的事 | 左侧入口及操作 |
| --- | --- |
| 新建数据集 | 选择「下载数据」，设置市场、天数、线程数和两个目录。点「预览范围」确认后点「开始下载」。指定交易对、截止日和成交额筛选在「更多选项」里 |
| 转换已有压缩包 | 选择「离线转换」，原始数据目录选包含 `futures` 或 `spot` 的上级文件夹，默认转换全部缓存 |
| 检查之前下载的数据 | 选择「完整性检查」，浏览到含 `report.json` 的数据集目录。检查后点「查看报告」，可搜索交易对、只看异常、选中一行查看缺口时段 |
| 补齐最近日期 | 选择「增量更新」，确认数据集后点「立即更新」。更新到上一个完整 UTC 日 |
| 每日自动更新 | 选择「定时更新」，选中已有数据集，填写北京时间，点「开启定时」。可最小化窗口，退出会关闭定时。下次打开需重新启用 |

界面默认选用 U 本位合约的公开历史数据、90 天、16 个下载线程，成交额不限。保留 USDT 计价、交易状态与币种排除规则。新下载和离线转换在保存位置下自动新建子目录，避免覆盖旧数据。任务运行时可点「停止」，程序等待当前处理安全结束，已验证的缓存可复用。

目录和选项保存在本机的 `.ui-settings.json`，不随代码提交。桌面版与命令行共用数据格式，以下命令行说明仅供需要时参考。

## 从工程根目录运行

```powershell
# 预览时间范围和符合条件的交易对数量
python .\binance_qlib\download.py --dry-run

# 下载全部符合条件的现货交易对，生成 Qlib 1min 数据
python .\binance_qlib\download.py
```

默认取截至昨天的 **30 个完整 UTC 日**，每个交易对最多 43,200 条记录。开盘时间为 UTC，日历连续包含周末。用 `--end 2025-01-31 --days 31` 可指定包含首尾的完整月份。

30 天数据齐全时，每个交易对的 7 个二进制文件合计约 1.15 MiB。原始 ZIP 缓存另占空间。每次运行会生成独立的数据集，历史输出不会被覆盖。

## 检查已经下载的数据

等首次下载完成后，找到包含 `report.json`、`features`、`instruments` 和 `calendars` 的目录。下面的 PowerShell 命令从工程根目录运行，先把两个示例路径改成你的实际路径。

```powershell
$dataset = "D:\BinanceData\qlib_90d"
$raw = "D:\BinanceData\raw"

# 检查已生成的文件。合约数据会查询公开目录，核对上线时间
python .\binance_qlib\maintain.py --output $dataset --cache $raw

# 还需要确认哪些缺口在公开历史接口中有记录时，用这一条
python .\binance_qlib\maintain.py --output $dataset --cache $raw --verify-gaps
```

检查会生成 `audit.json` 和 `gaps.csv`，不改动行情文件。加 `--offline` 时只使用本地报告和缓存中的上线时间。旧版数据没有原始二进制文件的散列值，首次检查能核对日历、交易对清单、7 个字段的偏移、长度、有效条数与空值位置，无法证明每笔历史价格都未被改动。新数据额外校验每个字段的 SHA-256。

| 报告字段 | 含义 |
| --- | --- |
| `window_absent_minutes` | 整个日历区间的分钟数减实际行数，对应旧版输出的“缺” |
| `pre_listing_minutes` | 根据[币安公开合约目录](https://developers.binance.com/docs/derivatives/usds-margined-futures/market-data/rest-api/Exchange-Information)中的 `onboardDate` 确认的上线前分钟数 |
| `unverified_minutes` | 无可靠上线时间时，首条数据之前无法判定的分钟数 |
| `missing_minutes` | 扣除以上两类后仍无记录的分钟数。缺口位置分为开头、中间、结尾或整段无数据 |
| `gaps` | 每段缺口的起止时间和分钟数，时间为 UTC，含首尾 |

`--verify-gaps` 只复查已定位的缺口，缺口很多时会额外发出较多请求。`found_at_source` 表示本地缺失且接口有记录，`absent_at_source` 表示接口也未返回记录。后者可能涉及停牌、到期或数据源空缺。未核实的列留空，接口异常另记在 `source_error`。复查不会拿相邻价格补空。

## 增量更新和每天 20:00 运行

```powershell
# 单次更新。已覆盖目标日期时直接跳过
python .\binance_qlib\maintain.py --output $dataset --cache $raw --update

# 每天北京时间 20:00 更新。可先在末尾加 --dry-run 预览
python .\binance_qlib\maintain.py --output $dataset --cache $raw --update --daily-at 20:00
```

- 定时模式需要保持进程运行，按 Ctrl+C 停止。没有注册开机启动或系统计划任务。进程关闭期间漏掉的日期会在下次成功更新时一并追加。
- 更新到最近一个完整 UTC 日。北京时间 20:00 运行时，最新记录是当天北京时间 07:59。单次更新可用 `--end YYYY-MM-DD` 指定更早的截止日。
- 保留原始起始日和原名单，90 天数据追加一天后为 91 天。新上市品种不会自动加入，原来缺失的分钟也不会自动改写。已有正常文件只请求新增日期，原先失败或没有记录的交易对会重试原区间。
- 会先在数据集内构建临时副本并复查，建议预留至少一份完整数据集的空间。新增区间不完整或有交易对失败时保留旧版，检查 `last_failed_update.json`。旧区间的问题保留在质量报告中。文件逐一替换，发布期间避免其他进程同时读取或写入。正常异常会尝试回滚，断电或强制终止后如有 `.maintenance.lock` 和 `.qlib-update-*`，先核对进程、备份和文件状态。
- 检查和单次更新的退出码为 `0`（通过或无需更新）、`1`（错误或无数据）、`2`（存在缺口或起点待核实）。下载命令加 `--strict` 时也会返回质量告警码 2。

## 指定目录和离线转换

下载最近 30 个完整 UTC 日的 USDT 合约公开行情并直接生成 Qlib 数据。下例关闭成交额上下限，保留交易状态和币种排除规则。

```powershell
python .\binance_qlib\download.py --market futures --min-volume 0 --max-volume 0 --days 30 --workers 16 --cache "D:\BinanceData\raw" --output "D:\BinanceData\qlib_30d"
```

如果已经下载过，以下命令可单独把指定市场的全部缓存转换成 Qlib 数据。它不联网，也不重新获取或筛选交易对名单。

```powershell
python .\binance_qlib\download.py --offline --market futures --cache "D:\BinanceData\raw" --output "D:\BinanceData\qlib_all"
```

- `--cache` 指向缓存根目录。上例实际读取 `D:\BinanceData\raw\futures\<交易对>\` 下的文件。之前使用默认缓存时，离线运行也可省略 `--cache`。
- 离线模式默认覆盖缓存中的所有日期。完整月包可能包含最初请求区间之前的数据。要精确重建某个区间，可加 `--days 30 --end YYYY-MM-DD` 指定天数和最后一个 UTC 日。加 `--dry-run` 可先预览日期、交易对数量和路径。
- 重叠数据优先使用月包，其次为日包，最后为公开接口补取的 `.rest.json`。补取数据从本版本开始保存，以前未写入缓存的记录无法离线恢复。请保留对应的 `.CHECKSUM` 文件，校验失败的交易对会写入报告。
- `--output` 可以指定新目录或已有空目录。脚本自动创建缺失的父目录，并拒绝覆盖非空目录。

## 下载线程和速度

默认使用最多 **16 个下载线程**。所有交易对及其不同日期的文件共享这个上限。即使只选了一个交易对，也可以并发下载多个日包或月包。单个归档文件不会拆分，实际并发数取决于待下载的文件数。解压和 Qlib 写入使用独立线程池。

- 在原命令中用 `--workers 8`、`--workers 16` 或 `--workers 32` 调整并发。用 `--dry-run` 可查看每个交易对预计需要的归档文件数。
- 每完成一个交易对，终端显示累计下载量和平均速度。统计从下载阶段开始，包含校验和转换耗时，不计已有缓存的字节数。
- 直连归档站时，每个下载线程复用 HTTPS 连接。设置了 HTTPS 代理时沿用系统代理。遇到 HTTP 429 或 503 时，同一主机的下载线程共同退避。若反复限流或超时，可降低线程数。
- `--offline` 不创建下载线程，此时 `--workers` 只控制并行转换的交易对数量，默认 4。

## 筛选规则和参数

小盘币沿用工程中 [Go 默认配置](../internal/config/config.go) 和 [监控池过滤](../internal/market/universe.go) 的成交额口径。按脚本启动时的公开行情快照，保留状态为 `TRADING`、以 USDT 计价、过去 24 小时成交额在 **200,000 至 5,000,000 USDT** 之间（含边界）的交易对，排除同一名单的稳定币、法币和杠杆代币。保留全部符合条件的交易对，无 120 个上限。

这里的“小盘”用成交额近似衡量，与实际市值不同。脚本对整个时间区间使用同一份当前名单，指定历史结束日也不会还原当时的成分。已退市或当前不符合筛选条件的币种可能不在其中。

| 参数 | 含义 |
| --- | --- |
| `--market spot` / `--market futures` | 默认现货，后者读取 U 本位合约历史包。两个市场分开运行、分开存放 |
| `--min-volume` / `--max-volume` | 调整 24 小时 USDT 成交额上下限，0 表示关闭相应限制 |
| `--symbols BTCUSDT ETHUSDT` | 指定一个或多个完整代码，跳过自动筛选，适合验证数据或复用固定名单 |
| `--days` / `--end` | 天数 1–366，结束日格式为 YYYY-MM-DD，必须早于今天（UTC） |
| `--workers` | 全局下载线程上限，默认 16，范围 1–32。离线模式为转换线程上限，默认 4 |
| `--cache` | 原始数据缓存根目录，默认在脚本旁的 `cache/` |
| `--offline` | 从所选市场的本地缓存转换，默认覆盖全部已缓存的日期和交易对 |
| `--output` | 指定本次 Qlib 新目录或空目录。默认在脚本旁的 `output/` 下按市场、区间和运行时间新建 |

## 数据来源和完整性

- 从[币安公开数据归档](https://data.binance.vision/)下载 1m K 线。已结束的月份优先取月包并按区间裁剪，月包不存在或只需一天时取日包。日包返回 404 时尝试从公开历史 K 线接口按日分页补取。只读取公开数据。
- 按[币安归档说明](https://github.com/binance/binance-public-data)验证 SHA-256，兼容毫秒及微秒时间戳、有表头和无表头 CSV。缓存校验通过后直接复用。要重新拉取上游修订的归档，可指定新的 `--cache` 目录。
- 新上市币种可能只有部分日期。首尾取实际数据范围，内部缺失分钟写入 `NaN`。每个交易对的有效条数、首尾时间、上线前空白、待核实分钟和已定位缺口或错误都记录在 `report.json`。
- 某个交易对失败或完全没有记录时，退出码为 1，成功的交易对仍可读取。网络问题恢复后重新运行即可复用已校验的压缩包。使用自定义 `--output` 时请指定新的路径。

## 在 Qlib 中读取

下载完成后，终端打印的 `provider_uri` 是本次数据集目录。目录遵循 [Qlib 本地文件格式](https://github.com/microsoft/qlib/blob/main/qlib/data/storage/file_storage.py)。

```text
<provider_uri>/
  calendars/1min.txt
  instruments/all.txt
  features/<小写交易对>/close.1min.bin
  report.json
```

在已安装微软 `pyqlib` 的 Python 环境里，将下面的路径替换为终端打印的目录。只读示例取第一个交易对的前五行。

```python
import qlib
from qlib.data import D

qlib.init(provider_uri=r"D:\path\to\dataset", kernels=1)
symbols = D.list_instruments(D.instruments("all"), freq="1min", as_list=True)
fields = ["$open", "$high", "$low", "$close", "$volume", "$amount", "$vwap"]
print(D.features(symbols[:1], fields, freq="1min").head())
```

价格字段为原始开高低收，`$volume` 为基础币成交量，`$amount` 为 USDT 成交额，`$vwap` 为成交额除以成交量（零成交量时为 `NaN`）。Qlib 使用小端 float32 存储，有浮点舍入误差。

离线自测可在工程根目录执行 `python -m unittest discover -s binance_qlib -v`。
