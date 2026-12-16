# Qlib 数据助手

将[币安公开行情](https://data.binance.vision/)转换为 Qlib `1min` 数据集。需要 Python 3.10+，桌面窗口另需 Tk。无需 API 密钥、Go 服务或前端。

## 桌面操作

保留完整的 `binance_qlib` 目录。Windows 双击 [启动数据助手.cmd](启动数据助手.cmd)，macOS 双击 [启动数据助手.command](启动数据助手.command)，Linux 桌面运行 [启动数据助手.sh](启动数据助手.sh)。本机选项保存在 `.ui-settings.json`。

| 功能 | 操作与结果 |
| --- | --- |
| 下载数据 | 选择市场、天数、原始数据目录和保存位置，点击「预览范围」或「开始下载」。筛选条件在「更多选项」中 |
| 离线转换 | 原始数据目录选包含 `futures/` 或 `spot/` 的上级目录，默认转换所选市场的全部缓存 |
| 完整性检查 | 选择含 `report.json` 的数据集，检查后点「查看报告」查看异常和缺口时段 |
| 增量更新 | 选择已有数据集，沿用原名单和起始日，追加至最近一个完整 UTC 日 |
| 定时更新 | 设置北京时间并开启。窗口可最小化，退出后定时停止，重开需重新启用 |

下载和离线转换会在保存位置新建子目录。增量更新会保留历史记录，不自动加入新上市品种。北京时间 20:00 更新时，数据截止到当天北京时间 07:59。新增区间不完整或更新失败时保留原数据。

## 默认值与筛选

| 入口 | 市场 | 完整 UTC 日 | 24 小时成交额范围 |
| --- | --- | --- | --- |
| 桌面窗口 | U 本位合约 | 90 天 | 不限 |
| `download.py` | 现货 | 30 天 | 200,000 至 5,000,000 USDT，含边界 |

自动筛选使用启动时的交易对名单，保留状态为 `TRADING`、以 USDT 计价的品种，并应用[币种排除规则](public_data.py)。成交额用于筛选流动性，不能代表市值。指定历史结束日不会还原当时的交易对名单。

## 网络代理

点击左下角「网络代理」，填写 `socks5://127.0.0.1:1080` 或 `http://127.0.0.1:7890` 并保存。HTTP 代理需支持 CONNECT。`socks5://` 和 `socks5h://` 均由代理解析目标域名。地址不能包含账号或密码。

- 桌面设置或命令行 `--proxy` 优先。留空时依次读取 `socks5_proxy`、`https_proxy`、`http_proxy`、`all_proxy`，取首个非空值，兼容大写。均未设置时沿用系统网络设置。
- 仅代理外网请求。本机、私有和链路本地 IP、单段主机名及 `.local`、`.lan`、`.internal` 等内网名称直连。环境变量模式下用 `no_proxy` 补充内网域名、IP 或网段。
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
| `unverified_minutes` | 缺少可靠上线时间时，首条记录之前无法判定的分钟数 |
| `missing_minutes` | 扣除上线前和待核实时段后仍缺失的分钟数 |
| `found_at_source` / `absent_at_source` | 联网复核后，公开接口有记录或同样无记录的分钟数。未核实的值留空 |

- `report.json` 记录数据集范围和各交易对的覆盖情况。`audit.json` 记录检查结果，`gaps.csv` 列出缺口时段。检查不会改写行情。
- 归档包按 SHA-256 校验。检查会核对日历、交易对清单、字段长度、偏移和空值位置，有原始散列值时再验证文件内容。
- 更新需要临时副本空间。发布期间请勿并发读写数据集。新增数据未通过完整性检查时，详情见 `last_failed_update.json`。

## 命令行

在仓库根目录运行。下例使用相对路径，`--cache` 指向原始缓存根目录。下载和转换的 `--output` 须为新目录或空目录，检查和更新使用已有数据集。

```sh
# 下载并转换
python binance_qlib/download.py --market futures --days 90 --min-volume 0 --max-volume 0 --cache raw --output qlib_90d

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
| `--days` / `--end` | 1–366 天，截止日为已结束的 UTC 日期，格式为 `YYYY-MM-DD` |
| `--workers` | 1–32 个线程，下载默认 16，离线转换默认 4 |
| `--dry-run` | 预览任务，不写入数据集 |
| `maintain.py --offline` | 仅检查本地文件，不联网 |

检查和单次更新的退出码为 `0`（通过或无需更新）、`1`（错误或无数据）、`2`（存在缺口或起点待核实）。下载加 `--strict` 时也会返回质量告警码 `2`。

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
