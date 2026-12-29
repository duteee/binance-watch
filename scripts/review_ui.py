"""Run the bundled Windows review app offline in an isolated profile.

Run from the project root with the quant interpreter and websocket-client.
Set BT_HEADLESS_CHROME if Chrome headless shell is outside Puppeteer's cache.
Never starts cmd/server or loads production configuration.
"""

import base64
import json
import os
import re
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from urllib.request import urlopen

import websocket

if sys.platform == "win32":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.stderr.reconfigure(encoding="utf-8")

root = Path("bin/review-evidence")
root.mkdir(parents=True, exist_ok=True)
if not __debug__:
    raise RuntimeError("Checks require Python assertions")
exe = os.environ.get("BT_HEADLESS_CHROME") or next(
    (Path.home() / ".cache/puppeteer/chrome-headless-shell").rglob("chrome-headless-shell.exe"), None
)
if not exe:
    raise RuntimeError("Set BT_HEADLESS_CHROME to a local Chrome headless shell executable")
with tempfile.TemporaryDirectory(ignore_cleanup_errors=True) as tmp:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    server = subprocess.Popen(
        [str(Path("bin/binance-review.exe").resolve()), "-port", str(port)],
        cwd=tmp,
        env=dict(os.environ, TEMP=tmp, TMP=tmp),
        stderr=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        creationflags=subprocess.CREATE_NO_WINDOW,
    )
    p = subprocess.Popen(
        [
            exe,
            "--remote-debugging-port=0",
            "--no-first-run",
            "--disable-background-networking",
            "--disable-gpu",
            "--no-proxy-server",
            "--user-data-dir=" + tmp,
            "--window-size=736,860",
            "about:blank",
        ],
        stderr=subprocess.PIPE,
        creationflags=subprocess.CREATE_NO_WINDOW,
    )
    try:
        for i in range(60):
            line = p.stderr.readline().decode(errors="ignore")
            m = re.search(r"ws://127.0.0.1:(\d+)/", line)
            if m:
                break
        page = json.load(urlopen("http://127.0.0.1:" + m[1] + "/json/list"))[0]
        w = websocket.create_connection(page["webSocketDebuggerUrl"], timeout=5, suppress_origin=True)
        seq = 0

        def call(method, **kw):
            global seq
            seq += 1
            w.send(json.dumps(dict(id=seq, method=method, params=kw)))
            while True:
                res = json.loads(w.recv())
                if res.get("id") == seq:
                    return res["result"]

        call("Page.enable")
        addr = "http://127.0.0.1:" + str(port)
        for j in range(40):
            try:
                if urlopen(addr + "/api/health", timeout=0.3).status == 200:
                    break
            except Exception:
                time.sleep(0.1)
        call(
            "Emulation.setDeviceMetricsOverride",
            width=1440,
            height=980,
            deviceScaleFactor=1,
            mobile=False,
        )

        def js(src):
            event = call("Runtime.evaluate", expression=src, returnByValue=True)
            if event.get("exceptionDetails"):
                raise Exception(str(event)[:390])
            return event["result"].get("value")

        def grab(n):
            (root / (n + ".png")).write_bytes(
                base64.b64decode(
                    call(
                        "Page.captureScreenshot",
                        format="png",
                        clip=dict(
                            x=0,
                            y=0,
                            width=390 if n == "narrow" else 1440,
                            height=800 if n == "narrow" else 980,
                            scale=1 if n == "narrow" else 0.9,
                        ),
                    )["data"]
                )
            )

        def text():
            return js('document.querySelector(".control-workspace")?.innerText') or ""

        def click(label, selector=".control-workspace button"):
            action = (
                "(()=>{const b=Array.from(document.querySelectorAll(" + json.dumps(selector)
                + ")).find(b=>[b.innerText.trim(),b.ariaLabel].includes(" + json.dumps(label)
                + ")&&!b.disabled); if(!b)return false; b.click();return true})()"
            )
            for _ in range(40):
                if js(action):
                    time.sleep(0.25)
                    return
                time.sleep(0.1)
            raise AssertionError((label, text()[:300]))

        # Build two drafts and verify that the weekly backtest interval
        # switches off the live control. Only disabled definitions are saved
        # to cmd/review's temporary strategy directory.
        # A distinct URL ensures the later /#risk visit mounts a fresh app.
        call("Page.navigate", url=addr + "/?view=drafts")
        # The offline server owns an in-memory configuration. A blank loss
        # limit must not become an explicit zero when the form is saved.
        click("风控中心", "header button")
        click("风险限额")
        def set_loss_limit(value):
            assert js("""(() => {
                const el = document.querySelector('#setting-dailyLossLimitUsdt');
                if (!el) return false;
                Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, """
                      + json.dumps(value) + """);
                el.dispatchEvent(new Event("input", {bubbles: true}));
                return true;
            })()""")
        set_loss_limit("")
        assert js("""[...document.querySelectorAll('.cc-bottom button')].some(b =>
                     b.innerText.trim() === '核对并保存' && b.disabled)""")
        set_loss_limit("2600")
        click("核对并保存")
        click("保存并热更新", "dialog[open] button")
        with urlopen(addr + "/api/config", timeout=2) as response:
            saved = json.load(response)
        assert saved["risk"]["dailyLossLimitUsdt"] == 2600 and saved["execution"]["mode"] == "off"
        print("settings rejected blank loss limit and saved complete offline form OK")
        click("关闭风控中心")
        click("策略库", "header button")
        library = 'dialog[open][aria-label="策略库"]'

        def choose_template(name):
            click("新建", library + " button")
            click(name, 'dialog[open][aria-label="新建策略"] button')

        choose_template("基础策略")
        assert js("document.body.innerText.includes('新建策略') && document.body.innerText.includes('条件组')")
        choose_template("异动激活 · 均线反手")
        assert js("""[...document.querySelectorAll("#strategy-basic input")].some(e => e.value === "小盘异动 5m 双均线反手")""")
        assert js("""(() => {
            const period = [...document.querySelectorAll('#strategy-basic select')].find(s => s.querySelector('option[value="1w"]'));
            if (!period || period.value !== '5m') return false;
            period.value = '1w';
            period.dispatchEvent(new Event('change', {bubbles: true}));
            return true;
        })()""")
        time.sleep(0.15)
        assert js("""[...document.querySelectorAll('[role="switch"]')].some(s =>
            s.parentElement.innerText.includes("启用扫描") && s.disabled && s.getAttribute("aria-checked") === "false")""")
        click("创建策略", library + " button")
        click("", library + ' button[title="复制策略"]')
        copied = """[...document.querySelectorAll("#strategy-basic input")].some(e =>
                    e.value === "小盘异动 5m 双均线反手 副本")"""
        for _ in range(40):
            if js(copied):
                break
            time.sleep(0.1)
        assert js(copied), js("document.querySelector('#strategy-basic').innerText.slice(0, 400)")
        click("关闭", library + " button")
        print("new draft, strategy template, weekly interval and clone selection OK")
        call("Page.navigate", url=addr + "/#risk")
        time.sleep(0.9)
        for _ in range(40):
            if "影子权益" in text():
                break
            time.sleep(0.1)
        print("startup", text()[:150])
        grab("account")
        print(
            "header",
            js(
                "Array.from(document.querySelectorAll('header')).map(e=>[e.clientWidth,e.scrollWidth,e.scrollHeight])"
            ),
        )
        assert "影子权益" in text()
        click("暂停开仓", "header button")
        click("确认暂停开仓", "dialog[open] button")
        time.sleep(0.15)
        print("halt", text()[:90])
        assert "禁止新增风险" in text()
        click("核对后恢复")
        click("确认恢复开仓", "dialog[open] button")
        assert "禁止新增风险" not in text()
        for retired in ["期现配对演练", "组合验证", "持续配对", "核对后启用配对", "折扣凯利"]:
            assert retired not in text(), retired
        assert "存量退出" not in text()
        click("故障演练")
        print("fault", text()[:350])
        assert "通过" in text()
        grab("drills")
        for title in [
            "正常退出",
            "薄盘口分批退出",
            "永续减仓被拒",
            "永续减仓成交 40%",
            "减仓回报丢失",
            "回购回报丢失",
            "回购失败",
            "还币回报丢失",
        ]:
            click(title)
            assert (
                "通过" in text()
                and "最终核查" in text()
                and js("document.querySelector('.rd-line.rd-left button[aria-pressed=true]').innerText")
                == title
            )
            if "丢失" in title:
                assert "查单终态" in text()
            assert "已核清仓位和负债" in text() and "预置双腿各 10 币" in text()
        print("offline account, no retired strategy panels, eight exit-only drills OK")
        for width in [1366, 1024, 390]:
            call(
                "Emulation.setDeviceMetricsOverride",
                width=width,
                height=800,
                deviceScaleFactor=1,
                mobile=False,
            )
            time.sleep(0.12)
            for label in ["故障演练", "风险概览"]:
                click(label)
                assert js(
                    "Array.from(document.querySelectorAll('.control-workspace,.cc-body')).every(e=>e.scrollWidth<=e.clientWidth)"
                ), (label, width, text()[:120])
                assert label in text()
                if width == 390 and label == "故障演练":
                    grab("narrow")
            print(
                width,
                js(
                    "Array.from(document.querySelectorAll('.control-workspace,.cc-body')).map(e=>[e.clientWidth,e.scrollWidth])"
                ),
            )
        w.close()
    finally:
        p.terminate()
        server.terminate()
        p.wait(timeout=8)
        server.wait(timeout=8)
