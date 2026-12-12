# ============================================================
# 币安小盘监控与自动化交易系统 — 一键启动
#
# 用法（在仓库根目录执行）:
#   make            一键启动：编译后端 + 装前端依赖 + 后台起后端 + 前台起前端
#   make up         同上
#   make backend    只跑后端（前台，端口 8080）
#   make frontend   只跑前端（端口 5173，被占用时 Vite 自动顺延）
#   make build      编译后端二进制 + 构建前端生产包
#   make verify     go vet + 类型检查 + 全量构建
#   make kill       杀掉占用后端端口的老进程（含 go run 起的临时进程）+ 同名残留进程
#   make stop       同 kill（兼容别名）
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

PORT_FRONTEND ?= 5173
ADDR  ?= :8080
PORT  := $(patsubst :%,%,$(ADDR))

ifeq ($(OS),Windows_NT)
  BIN          := bin/binance-trader.exe
  BACKEND_BG   := cmd /c start /B bin\\binance-trader.exe -config configs/config.json
  BACKEND_RUN  := $(BIN) -config configs/config.json
  # 按端口杀占用者（覆盖 go run 的临时 exe——其镜像名不是 binance-trader.exe，taskkill 按名杀不掉），再按镜像名兜底清残留。
  KILL_CMD     := powershell -NoProfile -ExecutionPolicy Bypass -Command "$$pids = @(Get-NetTCPConnection -LocalPort $(PORT) -State Listen -ErrorAction SilentlyContinue | Select-Object -ExpandProperty OwningProcess -Unique); foreach ($$id in $$pids) { if ($$id -gt 0) { Stop-Process -Id $$id -Force -ErrorAction SilentlyContinue; Write-Host ('killed port $(PORT) pid ' + $$id) } }; taskkill /IM binance-trader.exe /F; Write-Host 'kill done'"
  CLEAN_CMD    := if exist bin rmdir /s /q bin & if exist frontend\dist rmdir /s /q frontend\dist
  NPM_SEQ      := cd frontend && $(NPM) install --no-audit --no-fund & $(NPM) install-scripts approve esbuild & $(NPM) install --no-audit --no-fund
else
  BIN          := bin/binance-trader
  BACKEND_BG   := ./$(BIN) -config configs/config.json &
  BACKEND_RUN  := ./$(BIN) -config configs/config.json
  # 按端口杀占用者（覆盖 go run 的临时进程），再按名兜底。
  KILL_CMD     := (lsof -ti tcp:$(PORT) -sTCP:LISTEN | xargs -r kill -9 2>/dev/null || true); (pkill -9 -f binance-trader || true); echo kill done
  CLEAN_CMD    := rm -rf bin frontend/dist
  NPM_SEQ      := cd frontend && $(NPM) install --no-audit --no-fund; $(NPM) install-scripts approve esbuild || true; $(NPM) install --no-audit --no-fund
endif

.DEFAULT_GOAL := up
.PHONY: up dev backend frontend build build-backend build-frontend         install-frontend verify vet test stop kill clean help

## 一键启动全栈：先杀占用端口的老后端（防新进程起不来还以为在跑新版），再编译起新后端 + 前台前端
up: kill build-backend install-frontend
	@echo === Backend: http://127.0.0.1$(ADDR)  Frontend: http://127.0.0.1:$(PORT_FRONTEND) ===
	$(BACKEND_BG)
	cd frontend && $(NPM) run dev -- --host 127.0.0.1 --port $(PORT_FRONTEND)

dev: up

## 只启动后端（前台运行，适合开第二个终端）；先杀老进程再构建启动
backend: kill build-backend
	$(BACKEND_RUN)

## 只启动前端开发服务器
frontend: install-frontend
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

verify: vet test build
	cd frontend && $(NPM) run typecheck
	@echo VERIFY_OK

## 杀掉占用后端端口的老进程（含 go run 临时进程）及同名残留（不报错：没有进程也成功）
kill:
	$(KILL_CMD)

## 停止后台运行的后端进程（kill 的别名）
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
	@echo "make verify     go vet + typecheck + full build"
	@echo "make kill       kill old backend process listening on $(PORT) (make/up/backend run it first)"
	@echo "make stop       alias of kill"
	@echo "make clean      remove bin/ and frontend/dist"
	@echo "env BT_UNIVERSE=spot|futures  real binance universe, default spot via vision mirror"
