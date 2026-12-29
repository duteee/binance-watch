# ============================================================
# 币安小盘监控与自动化交易系统 — 一键启动
#
# 用法（在仓库根目录执行）:
#   make            一键启动：编译后端 + 装前端依赖 + 后台起后端 + 前台起前端
#   make up         同上
#   make backend    只跑后端（前台，端口 8080）
#   make frontend   只跑前端（端口 5173，被占用时 Vite 自动顺延）
#   make build      编译后端二进制 + 构建前端生产包
#   make verify     Go 静态检查、普通测试和竞态检测 + 类型检查 + 全量构建
#   make test-race  单独运行全量 Go 竞态检测（需可用的 C 编译器）
#   make kill       杀掉后端与前端相关进程（占用 8080/5173 端口、binance-trader、vite/esbuild 残留）
#   make stop       同 kill（全停兼容别名）
#   make kill-backend / make kill-frontend   按需只杀单端进程
#   make clean      清理 bin/ 与 frontend/dist
#   make help       查看帮助
#
# 环境变量:
#   行情恒为真实币安；spot 默认走官方公开数据镜像 data-api.binance.vision，futures 走 fapi.binance.com
#   可用 BT_UNIVERSE=spot|futures、BT_API_BASE、BT_WS_BASE 覆盖端点
#   PORT_FRONTEND=5174 make frontend   指定前端端口
#
# Windows 提示: 需要 GNU Make（choco install make 或 scoop install make）；
# 本机已是 Chocolatey 版 GNU Make 4.4.1，可直接使用。
# ============================================================

GO    ?= go
NPM   ?= npm
NODE  ?= node
PYTHON ?= python

PORT_FRONTEND ?= 5173
ADDR  ?= :8080
PORT  := $(patsubst :%,%,$(ADDR))

ifeq ($(OS),Windows_NT)
  BIN               := bin/binance-trader.exe
  BACKEND_BG        := cmd /c start /B bin\\binance-trader.exe -config configs/config.json
  BACKEND_RUN       := $(BIN) -config configs/config.json
  # 后端：按端口杀占用者（覆盖 go run 的临时 exe），再按镜像名兜底清残留。
  KILL_BACKEND_CMD  := @powershell -NoProfile -ExecutionPolicy Bypass -Command "$$pids = @(Get-NetTCPConnection -LocalPort $(PORT) -State Listen -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess -Unique); foreach ($$id in $$pids) { if ($$id -gt 0) { cmd /c taskkill /PID $$id /T /F 2>$$null | Out-Null; Stop-Process -Id $$id -Force -ErrorAction SilentlyContinue; Write-Host ('killed backend port $(PORT) pid ' + $$id) } }; Get-Process -Name 'binance-trader' -ErrorAction SilentlyContinue | ForEach-Object { Stop-Process -Id $$_.Id -Force -ErrorAction SilentlyContinue; Write-Host ('killed backend pid ' + $$_.Id) }; Write-Host 'kill backend done'"
  # 前端：按前端端口 $(PORT_FRONTEND) 占用者及本仓库 frontend 目录下的 vite/esbuild 进程精确清理（含子进程树），避免误杀其他项目 Node。
  KILL_FRONTEND_CMD := @powershell -NoProfile -ExecutionPolicy Bypass -Command "$$feDir = (Resolve-Path 'frontend' -ErrorAction SilentlyContinue).Path; $$pids = @(Get-NetTCPConnection -LocalPort $(PORT_FRONTEND) -State Listen -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess -Unique); if ($$feDir) { $$pids += @(Get-Process -Name 'esbuild' -ErrorAction SilentlyContinue | Where-Object { $$_.Path -and $$_.Path.IndexOf($$feDir, [System.StringComparison]::OrdinalIgnoreCase) -ge 0 } | Select-Object -ExpandProperty Id); try { $$pids += @(Get-CimInstance Win32_Process -ErrorAction Stop | Where-Object { ($$_.Name -eq 'node.exe' -or $$_.Name -eq 'esbuild.exe') -and $$_.CommandLine -and $$_.CommandLine.IndexOf($$feDir, [System.StringComparison]::OrdinalIgnoreCase) -ge 0 } | Select-Object -ExpandProperty ProcessId) } catch {} }; $$pids = @($$pids | Where-Object { $$_ -gt 0 -and $$_ -ne $$PID } | Select-Object -Unique); foreach ($$id in $$pids) { cmd /c taskkill /PID $$id /T /F 2>$$null | Out-Null; Stop-Process -Id $$id -Force -ErrorAction SilentlyContinue; Write-Host ('killed frontend pid ' + $$id) }; Write-Host 'kill frontend done'"
  CLEAN_CMD         := if exist bin rmdir /s /q bin & if exist frontend\dist rmdir /s /q frontend\dist
  NPM_SEQ           := cd frontend && $(NPM) install --no-audit --no-fund & $(NPM) install-scripts approve esbuild & $(NPM) install --no-audit --no-fund
else
  BIN               := bin/binance-trader
  BACKEND_BG        := ./$(BIN) -config configs/config.json &
  BACKEND_RUN       := ./$(BIN) -config configs/config.json
  # 后端：按端口杀占用者（覆盖 go run 的临时进程），再按名兜底。
  KILL_BACKEND_CMD  := @(lsof -ti tcp:$(PORT) -sTCP:LISTEN | xargs -r kill -9 2>/dev/null || true); (pkill -9 -f binance-trader || true); echo kill backend done
  # 前端：按端口与本仓库 frontend vite 进程清理。
  KILL_FRONTEND_CMD := @(lsof -ti tcp:$(PORT_FRONTEND) -sTCP:LISTEN | xargs -r kill -9 2>/dev/null || true); (pkill -9 -f "$(CURDIR)/frontend.*vite" || true); echo kill frontend done
  CLEAN_CMD         := rm -rf bin frontend/dist
  NPM_SEQ           := cd frontend && $(NPM) install --no-audit --no-fund; $(NPM) install-scripts approve esbuild || true; $(NPM) install --no-audit --no-fund
endif

.DEFAULT_GOAL := up
.PHONY: up dev backend frontend build build-backend build-frontend \
        install-frontend verify vet test test-race test-frontend test-models test-qlib \
        stop kill kill-backend kill-frontend clean help

## 一键启动全栈：先杀老前后端进程，再编译起新后端 + 前台前端
up: kill build-backend install-frontend
	@echo === Backend: http://127.0.0.1$(ADDR)  Frontend: http://127.0.0.1:$(PORT_FRONTEND) ===
	$(BACKEND_BG)
	cd frontend && $(NPM) run dev -- --host 127.0.0.1 --port $(PORT_FRONTEND)

dev: up

## 只启动后端（前台运行，适合开第二个终端）；仅先杀老后端进程
backend: kill-backend build-backend
	$(BACKEND_RUN)

## 只启动前端开发服务器；先清掉占用同端口的老前端进程避免顺延串端口
frontend: kill-frontend install-frontend
	cd frontend && $(NPM) run dev -- --host 127.0.0.1 --port $(PORT_FRONTEND)

## 编译后端二进制 + 构建前端生产包
build: build-backend build-frontend

build-backend:
	$(GO) build -o $(BIN) ./cmd/server
	@echo backend built: $(BIN)

build-frontend: install-frontend
	cd frontend && $(NPM) run build

## 安装前端依赖（esbuild 在部分 npm 版本需批准安装脚本，已自动处理）
install-frontend: frontend/node_modules

frontend/node_modules: frontend/package.json
	$(NPM_SEQ)

## 静态检查 + 全量构建验证
vet:
	$(GO) vet ./...

test:
	$(GO) test ./...

# 只为竞态检测启用 CGO。禁用测试缓存，每次验证都实际执行并发路径。
test-race: override export CGO_ENABLED := 1
test-race:
	$(GO) test -race -count=1 ./...

test-frontend:
	$(NODE) --test $(wildcard frontend/tests/*.test.mjs)

test-models:
	$(PYTHON) -B -m unittest discover -s python -p "test_*.py"

test-qlib:
	$(PYTHON) -m unittest discover -s binance_qlib -p "test_*.py"

verify: vet test test-race build
	cd frontend && $(NPM) run typecheck
	@echo VERIFY_OK

## 仅杀后端进程（端口 $(PORT) + binance-trader）
kill-backend:
	$(KILL_BACKEND_CMD)

## 仅杀前端进程（端口 $(PORT_FRONTEND) + 本仓库 frontend vite/esbuild）
kill-frontend:
	$(KILL_FRONTEND_CMD)

## 全杀：同时清掉后端与前端进程（没有进程也正常退出）
kill: kill-backend kill-frontend

## 全停（kill 的别名）
stop: kill

## 清理构建产物（不删 data/ 流水与 node_modules）
clean:
	$(CLEAN_CMD)
	@echo clean done

help:
	@echo "make            one-click start backend + frontend"
	@echo "make backend    run backend only, foreground, port 8080"
	@echo "make frontend   run frontend dev server only"
	@echo "make build      build backend binary and frontend dist"
	@echo "make verify     go vet + tests + race detection + typecheck + full build"
	@echo "make test-race  run all Go tests with the race detector (requires a C compiler)"
	@echo "make kill       kill BOTH backend ($(PORT)) and frontend ($(PORT_FRONTEND) / vite) processes"
	@echo "make kill-backend / make kill-frontend   kill single service only"
	@echo "make stop       alias of kill"
	@echo "make clean      remove bin/ and frontend/dist"
	@echo "env BT_UNIVERSE=spot|futures  real binance universe, default spot via vision mirror"
