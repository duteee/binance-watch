# Qlib 数据助手

将[币安公开行情](https://data.binance.vision/)转换为 Qlib `1min` 数据集。需要 Python 3.10+，桌面窗口另需 Tk。无需 API 密钥、Go 服务或前端。

## 桌面操作

保留完整的 `binance_qlib` 目录。Windows 双击 [启动数据助手.cmd](启动数据助手.cmd)，macOS 双击 [启动数据助手.command](启动数据助手.command)，Linux 桌面运行 [启动数据助手.sh](启动数据助手.sh)。本机选项保存在 `.ui-settings.json`。

| 功能 | 操作与结果 |
| --- | --- |
| 下载数据 | 选择市场和范围，设置原始数据目录及保存位置。「预览范围」显示交易对数量、预计分钟数、下载量和磁盘占用 |
| 继续下载 | 点击「继续下载…」，选择上次未完成的下载子目录，沿用原日期、名单及缓存路径 |
| 离线转换 | 原始数据目录选包含 `futures/` 或 `spot/` 的上级目录，默认转换所选市场的全部缓存 |
| 完整性检查 | 选择含 `report.json` 的数据集，检查后点「查看报告」查看异常和缺口时段 |
| 增量更新 | 选择已有数据集，沿用原名单和起始日，追加至最近一个完整 UTC 日 |
| 定时更新 | 设置北京时间并开启。独立后台进程每天执行。重开窗口可查看下次运行时间或点「关闭定时」 |

关闭窗口后，已提交的任务和定时更新继续运行。重新打开助手可查看最近一项任务的进度并手动停止。「关闭定时」只取消后续调度。每份助手目录允许同时运行一个定时器和一个数据任务，定时到点时如有任务进行中会等待它结束。后台状态与最近一次进度保存在本地 `.ui-worker/`。电脑关机、注销或后台进程退出后不提供系统级自启，需要重新开启定时。

下载和离线转换会在保存位置新建子目录。增量更新会保留历史记录，不自动加入新上市品种。北京时间 20:00 更新时，数据截止到当天北京时间 07:59。新增区间不完整或更新失败时保留原数据。

### 多年数据和续传

- 数据范围可输入正整数天数，也可选 1、2、3、5 年或「全部历史」。选择「自定义日期」后填写起止日。日期按 UTC 计算，包含首尾两天，下载默认截止到昨天。年份按日历计算，包含闰日。
- 「全部历史」按所选交易对的归档和上线时间确定起点。离线转换选「全部」即可读取所选市场的全部缓存。数据集日期从 2017 年起，实际可用区间取决于品种。
- 预览只查目录和元数据，不下载 K 线、不创建数据集。Qlib 按 7 列 float32 和分钟日历估算。压缩包优先采用已知文件大小，其余按每分钟约 46 字节估算。已有校验文件的缓存暂不计入新增下载量，损坏的缓存会重新下载。
- 联网下载中断或部分失败时，保留输出目录中的 `.download.json`、`.progress/` 和原始缓存。继续下载会校验已完成交易对的 7 个文件，损坏或未完成的交易对从已校验的归档重新转换。续传以完整文件为单位，下载到一半的 ZIP 会重新获取。任务完成后自动移除检查点。
- 新建、续传、检查和增量任务共享目录中的 `.dataset.lock`。文件保留是正常现象，进程退出会释放系统锁。请勿在运行时手动删除。若存在旧版 `.maintenance.lock`，须先确认旧任务已退出并检查是否有未完成的更新。

## 默认值与筛选

| 入口 | 市场 | 完整 UTC 日 | 24 小时成交额范围 |
| --- | --- | --- | --- |
| 桌面窗口 | U 本位合约 | 90 天 | 不限 |
| `download.py` | 现货 | 30 天 | 200,000 至 5,000,000 USDT，含边界 |

默认自动筛选使用启动时的交易对名单，保留状态为 `TRADING`、以 USDT 计价的品种，并应用[币种排除规则](public_data.py)。成交额用于筛选流动性，不能代表市值。指定历史结束日不会还原当时的交易对名单。

**历史合约**　选择 U 本位合约，在「更多选项」勾选「包含退市合约」。自动选择会合并当前 USDT 合约和[币安历史归档](https://data.binance.vision/?prefix=data/futures/um/monthly/klines/)，包括交割合约，不使用当前成交额或默认币种排除规则。指定交易对时只处理指定名单。查询历史目录需要更多时间。

已知上线时间的合约从上线所在的 UTC 分钟开始写入。月包可能包含上线前的占位行情，个别合约在上线前一分钟也有成交。转换时会跳过这些记录，原始缓存保留。上线后即使成交量为零，有 K 线的分钟仍计入有效记录。

已确认交割的合约只保留交割前的分钟，避免使用交割后仍在归档中的占位行情。已交割合约移出当前名录后，重建与维护沿用缓存的官方交割时间。新官方时间优先，重新上市的合约不继承旧的截止时间。缺少官方交割时间的非在市合约使用实际归档范围，报告单独标出待核实的尾部。历史目录只能覆盖仍有公开文件的品种，不能完整还原每分钟的可交易名单。

## 网络代理

点击左下角「网络代理」，填写 `socks5://127.0.0.1:1080` 或 `http://127.0.0.1:7890` 并保存。HTTP 代理需支持 CONNECT。`socks5://` 和 `socks5h://` 均由代理解析目标域名。地址不能包含账号或密码。

- 桌面设置或命令行 `--proxy` 优先。留空时依次读取 `socks5_proxy`、`https_proxy`、`http_proxy`、`all_proxy`，取首个非空值，兼容大写。均未设置时沿用系统网络设置。
- 仅代理外网请求。本机、私有和链路本地 IP、单段主机名及 `.local`、`.lan`、`.internal` 等内网名称直连。手填代理、`--proxy` 和环境代理都遵循 `no_proxy` 或 `NO_PROXY`，例如 `no_proxy=.corp.example,edge.example:8443,198.51.100.0/24`。网段只匹配目标中的 IP，`*` 让所有目标直连。助手不读取交易后端的配置文件或 `BT_PROXY_SCOPE`。
- 设置从下一次联网任务生效，覆盖查询、归档和校验文件下载、补数、缺口复核及定时更新。代理失败不回退直连。离线任务不联网。

### HTTPS 证书

桌面压缩包内含 `truststore`。macOS 默认使用系统钥匙串，Windows 默认使用系统证书库。直接从源码运行时，若无可用的 `truststore`，则使用 Python 默认信任库。

网络使用自有 CA 时，在「网络代理 → 可信 CA 证书」选择管理员提供并已核实的 PEM 或 DER 证书。命令行支持 `--ca-file` 和 `SSL_CERT_FILE`。预览、下载和更新使用相同的验证规则，证书只对当前程序生效。请勿导入未知证书或私钥。

## 完整性与更新

**判断漏下载时看 `missing_minutes` 和联网复核结果。** 日历空白包含上线前和起点待核实的时段，不能直接当作漏下载。

| 字段 | 含义 |
| --- | --- |
| `window_absent_minutes` | 日历总分钟数减去实际记录数 |
| `pre_listing_minutes` | 根据合约上线时间确认的上线前分钟数 |
| `skipped_pre_listing_rows` | 转换时在所选区间内跳过的上线前原始记录条数，仅在有此类记录时写入 `report.json` |
| `post_delivery_minutes` | 根据合约交割时间排除的交割后分钟数 |
| `unverified_minutes` | 缺少可靠上线时间时，首条记录之前无法判定的分钟数 |
| `unverified_tail_minutes` | 非在市合约缺少可靠交割时间时，归档尾部之后无法判定的分钟数 |
| `missing_minutes` | 扣除上线前、交割后和待核实时段后仍缺失的分钟数 |
| `found_at_source` / `absent_at_source` | 联网复核后，公开接口有记录或同样无记录的分钟数。未核实的值留空 |

- `report.json` 记录数据集范围和各交易对的覆盖情况。`audit.json` 记录检查结果，`gaps.csv` 列出缺口时段。检查不会改写行情。
- 归档包按 SHA-256 校验。检查会核对日历、交易对清单、字段长度、偏移和空值位置，有原始散列值时再验证文件内容。
- 更新需要临时副本空间。发布期间请勿并发读写数据集。新增数据未通过完整性检查时，详情见 `last_failed_update.json`。

## 命令行

在仓库根目录运行。下例使用相对路径，`--cache` 指向原始缓存根目录。下载和转换的 `--output` 须为新目录或空目录，检查和更新使用已有数据集。

```sh
# 下载并转换
python binance_qlib/download.py --market futures --days 90 --min-volume 0 --max-volume 0 --cache raw --output qlib_90d

# 预览三年 USDT 合约，含退市合约。去掉 --dry-run 开始下载
python binance_qlib/download.py --market futures --years 3 --include-delisted --cache raw --output qlib_3y --dry-run

# 按起止日下载指定合约
python binance_qlib/download.py --market futures --symbols BTCUSDT --start 2020-01-01 --end 2025-12-31 --cache raw --output qlib_btc

# 恢复中断的下载
python binance_qlib/download.py --resume qlib_3y --workers 16

# 离线转换全部缓存
python binance_qlib/download.py --offline --market futures --cache raw --output qlib_all

# 检查数据并联网复核缺口
python binance_qlib/maintain.py --output qlib_90d --cache raw --verify-gaps

# 每天北京时间 20:00 更新，需保持进程运行。单次更新省略 --daily-at 20:00
python binance_qlib/maintain.py --output qlib_90d --cache raw --update --daily-at 20:00
```

| 参数 | 含义 |
| --- | --- |
| `--min-volume` / `--max-volume` | 成交额下限和上限，`0` 关闭对应限制 |
| `--symbols` | 用空格分隔完整代码，跳过自动筛选 |
| `--days` / `--years` / `--start` / `--all-history` | 四选一，分别指定天数、年数、起始日或全部历史 |
| `--end` | 已结束的 UTC 截止日，和起始日一样使用 `YYYY-MM-DD` 格式 |
| `--include-delisted` | 联网下载 U 本位历史合约，成交额上下限须省略或设为 0 |
| `--resume 目录` | 继续未完成的下载，可调整线程、代理和证书。无需再传入 `--output` 或 `--cache` |
| `--workers` | 1–32 个线程，下载默认 16，离线转换默认 4 |
| `--dry-run` | 预览任务，不写入数据集 |
| `maintain.py --offline` | 仅检查本地文件，不联网 |

检查和单次更新的退出码为 `0`（通过或无需更新）、`1`（错误或无数据）、`2`（存在缺口或边界待核实）。下载加 `--strict` 时也会返回质量告警码 `2`。

## 在 Qlib 中读取

在安装了 `pyqlib` 的环境中，将 `provider_uri` 指向含 `calendars/`、`instruments/` 和 `features/` 的数据集目录。

```text
<provider_uri>/
├── calendars/1min.txt                 UTC 分钟日历
├── instruments/all.txt                交易对及有效时间范围
├── features/<小写交易对>/
│   ├── open.1min.bin
│   ├── high.1min.bin
│   ├── low.1min.bin
│   ├── close.1min.bin
│   ├── volume.1min.bin
│   ├── amount.1min.bin
│   └── vwap.1min.bin
├── report.json                        数据集报告
├── gaps.csv                           缺口明细
└── audit.json                         完整性检查后生成
```

```python
import qlib
from qlib.data import D

qlib.init(provider_uri="qlib_90d", kernels=1)
symbols = D.list_instruments(D.instruments("all"), freq="1min", as_list=True)
fields = ["$open", "$high", "$low", "$close", "$volume", "$amount", "$vwap"]
print(D.features(symbols[:1], fields, freq="1min").head())
```

时间戳使用 UTC，字段以小端 `float32` 存储。交易对有效区间内的缺失分钟保留为 `NaN`。`$volume` 为基础币成交量，`$amount` 为 USDT 成交额，`$vwap` 为成交额除以成交量，零成交量时为 `NaN`。
