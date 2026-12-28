"""Qlib 数据助手。用本机 Tk 窗口管理独立的历史数据脚本。"""

from datetime import datetime
import json
from pathlib import Path
from queue import Empty, Queue
import re
from threading import Thread
import tkinter as tk
from tkinter import filedialog, font as tkfont, messagebox, ttk

from maintain import BEIJING, next_run
from quality import LABELS
from data_proxy import normalize_proxy, proxy_environment
from data_tls import create_tls_context
from ui_jobs import (CHECKS, CUSTOM, MARKETS, RANGES, folder, load_settings,
                     prepare, save_settings)
from ui_worker import Slot, job_from, read, write
from checkpoints import MANIFEST
from ui_platform import choose_font, reveal_folder


NAV = "#142739"
NAV_HOVER = "#20394C"
ACCENT = "#087E73"
MINT = "#65E1C6"
INK = "#142B3D"
MUTED = "#5D7182"
LINE = "#D9E2E8"
BG = "#F3F6F8"
WHITE = "#FFFFFF"
RED = "#B33744"
AMBER = "#AA6109"
FONT = None
PAGES = {
    "download": ("下载数据", "下载公开的 1 分钟行情，自动生成 Qlib 数据集。", "开始下载"),
    "convert": ("离线转换", "从本机缓存生成新的 Qlib 数据集，全程无需联网。", "开始转换"),
    "audit": ("完整性检查", "检查时间轴、缺失分钟和文件校验值，保留原始行情。", "开始检查"),
    "update": ("增量更新", "保留原有历史和交易对名单，追加到最近一个完整 UTC 日。", "立即更新"),
    "schedule": ("定时更新", "每天按北京时间执行增量更新。关闭窗口后仍会运行。", "开启定时"),
}


def font(size=14, bold=False):
    return (FONT, -size, "bold" if bold else "normal")


def label(parent, text, size=14, color=INK, bold=False, **kwargs):
    return tk.Label(parent, text=text, font=font(size, bold), bg=parent["bg"], fg=color,
                    anchor="w", bd=0, padx=0, pady=0, **kwargs)


def button(parent, text, action, primary=False, danger=False):
    style = "Danger" if danger else "Primary" if primary else "Standard"
    return ttk.Button(parent, text=text, command=action, style=f"{style}.TButton", cursor="hand2")


def entry(parent, variable):
    field = tk.Entry(parent, textvariable=variable, width=6, font=font(), bg=WHITE, fg=INK,
                     relief="flat", bd=0, highlightthickness=1, highlightbackground=LINE,
                     highlightcolor=ACCENT, insertbackground=INK, selectbackground=ACCENT)
    return field


def icon(parent, name, color):
    """侧栏线条图标，使用系统画布，避免字体或图标包依赖。"""
    c = tk.Canvas(parent, width=24, height=24, bg=parent["bg"], highlightthickness=0)
    def line(*xy):
        c.create_line(*xy, fill=color, width=2, capstyle="round", joinstyle="round")
    if name == "download":
        line(12, 3, 12, 15)
        line(7, 10, 12, 15, 17, 10)
        line(4, 15, 4, 20, 20, 20, 20, 15)
    elif name == "convert":
        line(4, 8, 20, 8, 16, 4)
        line(20, 16, 4, 16, 8, 20)
    elif name == "audit":
        line(12, 3, 20, 6, 19, 15, 16, 19, 12, 21, 8, 19, 5, 15, 4, 6, 12, 3)
        line(8, 12, 11, 15, 16, 10)
    elif name == "update":
        c.create_arc(4, 4, 20, 20, start=35, extent=280, style="arc", outline=color, width=2)
        line(20, 3, 20, 8, 15, 8)
    elif name == "schedule":
        c.create_oval(3, 3, 21, 21, outline=color, width=2)
        line(12, 7, 12, 12, 16, 14)
    return c


def panel(parent):
    return tk.Frame(parent, bg=WHITE, highlightthickness=1, highlightbackground=LINE, bd=0)


def dialog(parent, title, width, height):
    win = tk.Toplevel(parent, bg=WHITE)
    win.title(title)
    win.transient(parent)
    x = parent.winfo_rootx() + max(0, (parent.winfo_width() - width) // 2)
    y = parent.winfo_rooty() + max(0, (parent.winfo_height() - height) // 2)
    win.geometry(f"{width}x{height}+{max(0,x)}+{max(0,y)}")
    # X11 要等窗口映射完成后才能获取模态输入。
    win.bind("<Map>", lambda event: win.grab_set() if event.widget is win else None)
    return win


class Assistant:
    def __init__(self, root):
        global FONT
        self.root = root
        FONT = choose_font(tkfont.families(root), tkfont.nametofont("TkDefaultFont", root=root).actual("family"))
        root.title("Qlib 数据助手")
        root.configure(bg=BG)
        width = min(1080, root.winfo_screenwidth() - 40)
        height = min(730, root.winfo_screenheight() - 88)
        root.geometry(f"{width}x{height}")
        root.minsize(min(870, width), min(610, height))
        root.protocol("WM_DELETE_WINDOW", self.close)
        if root.tk.call("tk", "windowingsystem") == "aqua":
            root.createcommand("tk::mac::Quit", self.close)
        style = ttk.Style(root)
        if "clam" in style.theme_names():
            style.theme_use("clam")
        # 使用 ttk 绘制按钮，避免 macOS 原生按钮忽略背景色后白字不可见。
        for name, bg, fg, hover in (("Standard", "#EDF3F6", INK, "#DFEAEF"),
                                    ("Primary", ACCENT, WHITE, "#05685F"),
                                    ("Danger", "#FCECEE", RED, "#F8DCE0")):
            key = f"{name}.TButton"
            style.configure(key, font=font(14, name == "Primary"), background=bg, foreground=fg,
                            relief="flat", borderwidth=0, padding=(15, 7), width=0)
            style.map(key, background=[("disabled", "#EDF3F6"), ("active", hover)],
                      foreground=[("disabled", "#697D89")])
        style.configure("TCombobox", arrowsize=16, padding=7, bordercolor=LINE, foreground=INK,
                        lightcolor=WHITE, darkcolor=WHITE, background=WHITE, arrowcolor=MUTED)
        style.map("TCombobox", fieldbackground=[("readonly", WHITE)], bordercolor=[("focus", ACCENT)],
                  selectbackground=[("readonly", WHITE)], selectforeground=[("readonly", INK)])
        style.configure("Horizontal.TProgressbar", troughcolor="#E8EFF2", background=ACCENT,
                        thickness=7, borderwidth=0, bordercolor="#E8EFF2", lightcolor=ACCENT, darkcolor=ACCENT)
        style.configure("Treeview", rowheight=31, font=font(13), foreground=INK, background=WHITE)
        style.configure("Treeview.Heading", font=font(13, True), background=BG, foreground=INK)
        root.option_add("*TCombobox*Listbox.font", font())
        self.v = {k: tk.StringVar(root, value) for k, value in load_settings().items()}
        self.queue = Queue()
        self.job = self.schedule = self.due = None
        self.mode = "download"
        self.jobs, self.plans = Slot("job"), Slot("schedule")
        self.job_id = self.plan_id = None
        self.log_offset = 0
        self.sidebar()
        main = tk.Frame(root, bg=BG)
        main.pack(side="left", fill="both", expand=True, padx=28, pady=22)
        self.top = tk.Frame(main, bg=BG)
        self.top.pack(fill="x", pady=(0, 16))
        self.title = label(self.top, "", 25, INK, True)
        self.title.pack(anchor="w")
        self.desc = label(self.top, "", 13, MUTED)
        self.desc.pack(anchor="w", pady=(5, 0))
        self.form = panel(main)
        self.form.pack(fill="x")
        self.monitor(main)
        self.show("download")
        self.root.after(120, self.poll)

    def values(self):
        return {key: value.get().strip() for key, value in self.v.items()}

    def save(self):
        try:
            save_settings(self.values())
        except OSError as exc:
            self.log(f"无法保存设置  {exc}")

    def sidebar(self):
        side = tk.Frame(self.root, bg=NAV, width=194)
        side.pack(side="left", fill="y")
        side.pack_propagate(False)
        brand = tk.Frame(side, bg=NAV)
        brand.pack(anchor="w", padx=21, pady=(25, 32))
        logo = tk.Canvas(brand, width=35, height=36, bg=NAV, highlightthickness=0)
        logo.pack(side="left")
        for i, color in enumerate(("#238F85", "#40BDA8", MINT)):
            y = 22 - i * 6
            logo.create_polygon(1, y, 17, y - 8, 33, y, 17, y + 8, fill=color, outline=NAV, width=2)
        label(brand, "Qlib 数据助手", 17, WHITE, True).pack(side="left", padx=(8, 0))
        self.nav = {}
        for name, (title, _, _) in PAGES.items():
            if name in ("download", "audit"):
                heading = "数据导入" if name == "download" else "数据维护"
                label(side, heading, 12, "#86A0B5").pack(anchor="w", padx=25, pady=(13, 8))
            row = tk.Frame(side, bg=NAV, cursor="hand2")
            row.pack(fill="x", padx=12, pady=2)
            mark = tk.Frame(row, bg=NAV, width=3)
            mark.pack(side="left", fill="y")
            glyph = icon(row, name, "#BCD0DF")
            glyph.pack(side="left", padx=(12, 10), pady=10)
            caption = label(row, title, 15, "#D5E2EC")
            caption.pack(side="left")
            self.nav[name] = row, mark, glyph, caption
            for widget in (row, mark, glyph, caption):
                widget.bind("<Button-1>", lambda _, page=name: self.show(page))
        footer = tk.Frame(side, bg=NAV)
        footer.pack(side="bottom", fill="x", padx=22, pady=22)
        self.proxy_btn = button(footer, "", self.proxy_settings)
        self.proxy_btn.pack(fill="x", pady=(0, 5))
        self.refresh_proxy()
        self.plan_label = label(footer, "●  定时更新未开启", 12, "#9AB1C4")
        self.plan_label.pack(anchor="w", pady=(10, 0))
        self.clock = label(footer, "", 13, "#D5E2EC")
        self.clock.pack(anchor="w", pady=(6, 0))

    def monitor(self, parent):
        box = panel(parent)
        box.pack(fill="both", expand=True, pady=(16, 0))
        head = tk.Frame(box, bg=WHITE)
        head.pack(fill="x", padx=20, pady=(13, 9))
        label(head, "任务进度", 15, INK, True).pack(side="left")
        self.status = label(head, "●  空闲", 13, MUTED)
        self.status.pack(side="left", padx=15)
        self.percent = label(head, "", 13, ACCENT, True)
        self.percent.pack(side="left")
        self.stop_btn = button(head, "停止", self.stop, danger=True)
        self.report_btn = button(head, "查看报告", self.report)
        self.report_btn.pack(side="right")
        button(head, "打开目录", self.open_folder).pack(side="right", padx=8)
        self.bar = ttk.Progressbar(box, maximum=100)
        self.bar.pack(fill="x", padx=20)
        self.summary = label(box, "", 13, ACCENT, True)
        self.pane = pane = tk.Frame(box, bg="#F6F9FB")
        pane.pack(fill="both", expand=True, padx=20, pady=(10, 16))
        self.logs = tk.Text(pane, font=font(13), bg=pane["bg"], fg="#3D5668", bd=0, padx=12,
                            pady=8, wrap="word", state="disabled", spacing1=2, height=3)
        scroll = ttk.Scrollbar(pane, command=self.logs.yview)
        scroll.pack(side="right", fill="y")
        self.logs.configure(yscrollcommand=scroll.set)
        self.logs.pack(fill="both", expand=True)
        self.log("准备就绪。可以先预览下载范围，或选择已有数据集进行检查。")

    def show(self, mode):
        if self.job:
            return
        self.mode = mode
        for name, (row, mark, glyph, caption) in self.nav.items():
            on = name == mode
            bg = NAV_HOVER if on else NAV
            row.configure(bg=bg)
            mark.configure(bg=MINT if on else NAV)
            caption.configure(bg=bg, fg=WHITE if on else "#CEDBE6", font=font(15, on))
            glyph.configure(bg=bg)
        for w in self.form.winfo_children():
            w.destroy()
        title, desc, action = PAGES[mode]
        self.title.configure(text=title)
        self.desc.configure(text=desc)
        body = tk.Frame(self.form, bg=WHITE)
        body.pack(fill="x", padx=21, pady=18)
        new = mode in ("download", "convert")
        if new:
            local = mode == "convert"
            group = tk.Frame(body, bg=WHITE)
            group.pack(fill="x", pady=(0, 14))
            market = self.combo(group, 0, "市场", "market", list(MARKETS))
            market.bind("<<ComboboxSelected>>", lambda _: self.filter_summary(), add="+")
            key = "offline_days" if local else "days"
            span = self.combo(group, 1, "数据范围（可输入天数）", key,
                              ["全部" if local and s == "全部历史" else s for s in RANGES], True)
            span.bind("<<ComboboxSelected>>", lambda _: self.advanced() if self.v[key].get() == CUSTOM
                      else self.filter_summary(), add="+")
            self.combo(group, 2, "转换线程" if local else "下载线程", "offline_workers" if local else "workers",
                       ["1", "4", "8", "16", "24", "32"], True)
        elif mode != "schedule" or not self.schedule:
            self.path_row(body, "已有 Qlib 数据集", "dataset")
        if mode != "schedule" or not self.schedule:
            self.path_row(body, "原始数据目录", "cache")
        if new:
            self.path_row(body, "保存位置", "output")
            note = tk.Frame(body, bg=WHITE)
            note.pack(fill="x")
            if not local:
                button(note, "继续下载…", self.resume).pack(side="right")
            label(note, "预览可查看数据量及磁盘占用。日期和筛选条件见「更多选项」。", 12, MUTED).pack(side="left")
        elif mode == "audit":
            group = tk.Frame(body, bg=WHITE)
            group.pack(fill="x")
            self.combo(group, 0, "检查方式", "check", list(CHECKS))
        elif mode == "schedule":
            if self.schedule:
                action = "关闭定时"
                label(body, f"下次运行    {self.due:%Y-%m-%d %H:%M}  北京时间", 16, ACCENT, True).pack(anchor="w")
                label(body, self.schedule["dataset"], 13, INK, wraplength=540, justify="left").pack(anchor="w", pady=12)
                label(body, "如需更换数据集或运行时间，请先关闭定时。", 13, MUTED).pack(anchor="w")
            else:
                row = tk.Frame(body, bg=WHITE)
                row.pack(fill="x")
                label(row, "每天运行时间（北京时间）").pack(side="left")
                field = entry(row, self.v["clock"])
                field.configure(justify="center", width=9)
                field.pack(side="left", padx=12, ipady=7)
        else:
            label(body, "北京时间 20:00 运行时，最新完整记录截至当天 07:59。", 13, MUTED).pack(anchor="w")
        tk.Frame(body, bg="#E6EBEF", height=1).pack(fill="x", pady=(15, 13))
        foot = tk.Frame(body, bg=WHITE)
        foot.pack(fill="x")
        if new:
            button(foot, "更多选项", self.advanced).pack(side="left")
            self.filter_note = label(foot, "", 12, MUTED)
            self.filter_note.pack(side="left", padx=11)
            self.filter_summary()
        scheduling = mode == "schedule"
        self.go = button(foot, action, self.toggle_schedule if scheduling else self.start,
                         primary=True, danger=scheduling and bool(self.schedule))
        self.go.pack(side="right")
        if not scheduling:
            button(foot, "预览范围" if new else "预览", lambda: self.start(True)).pack(side="right", padx=10)

    def combo(self, group, column, title, key, choices, editable=False):
        group.columnconfigure(column, weight=1, uniform="fields")
        block = tk.Frame(group, bg=WHITE)
        block.grid(row=0, column=column, sticky="ew", padx=(15 if column else 0, 0))
        label(block, title, 13, MUTED).pack(anchor="w", pady=(0, 6))
        box = ttk.Combobox(block, textvariable=self.v[key], values=choices, font=font(), width=6,
                           state="normal" if editable else "readonly")
        box.pack(fill="x")
        box.bind("<<ComboboxSelected>>", lambda _: box.selection_clear())
        return box

    def path_row(self, parent, title, key):
        label(parent, title, 13, MUTED).pack(anchor="w", pady=(0, 5))
        row = tk.Frame(parent, bg=WHITE)
        row.pack(fill="x", pady=(0, 11))
        field = entry(row, self.v[key])
        field.pack(side="left", expand=True, fill="x", ipady=8)
        self.root.after_idle(lambda: field.xview_moveto(1) if field.winfo_exists() else None)

        def browse():
            try:
                path = Path(self.v[key].get().strip() or self.v["output"].get()).expanduser()
                initial = next((p for p in (path, *path.parents) if p.is_dir()), Path.home())
            except (OSError, RuntimeError, ValueError):
                initial = Path.home()
            result = filedialog.askdirectory(parent=self.root, title=f"选择{title}", initialdir=str(initial))
            if result:
                self.v[key].set(str(Path(result)))
                field.xview_moveto(1)
                self.save()
        button(row, "浏览…", browse).pack(side="left", padx=(10, 0))

    def filter_summary(self):
        values = self.values()
        prefix = "offline_" if self.mode == "convert" else ""
        msg = "指定交易对" if values[prefix + "symbols"] else "全部缓存" if prefix else "自动筛选"
        if not prefix and not values["symbols"]:
            msg = "成交额不限" if values["min"] == values["max"] == "0" else "已设成交额范围"
        if not prefix and MARKETS[values["market"]] == "futures" and values["include_delisted"] == "1":
            msg = "指定合约" if values["symbols"] else "含退市合约"
        if values[prefix + "days"] == CUSTOM and values[prefix + "start"]:
            msg += "  ·  " + values[prefix + "start"] + " 起"
        elif values[prefix + "end"]:
            msg += "  ·  " + values[prefix + "end"]
        self.filter_note.configure(text=msg)

    def advanced(self):
        local = self.mode == "convert"
        prefix = "offline_" if local else ""
        futures = not local and MARKETS[self.v["market"].get()] == "futures"
        win = dialog(self.root, "更多选项", 510, 350 if local else 540 if futures else 505)
        body = tk.Frame(win, bg=WHITE)
        body.pack(fill="both", expand=True, padx=24, pady=20)
        fields = [(prefix + "symbols", "指定交易对（用空格或逗号分隔，留空使用全部匹配项）"),
                  (prefix + "start", "开始日（UTC，YYYY-MM-DD，填写后使用自定义日期）"),
                  (prefix + "end", "结束日（UTC，YYYY-MM-DD，留空自动选择）")]
        if not local:
            fields += [("min", "24 小时成交额下限（USDT，0 为不限）"),
                       ("max", "24 小时成交额上限（USDT，0 为不限）")]
        edits, inputs = {}, {}
        for key, title in fields:
            label(body, title, 13, MUTED).pack(anchor="w", pady=(0, 5))
            edits[key] = tk.StringVar(win, self.v[key].get())
            inputs[key] = entry(body, edits[key])
            inputs[key].pack(fill="x", ipady=7, pady=(0, 12))
        if self.v[prefix + "days"].get() != CUSTOM:
            edits[prefix + "start"].set("")
        else:
            inputs[prefix + "start"].focus_set()
        if futures:
            edits["include_delisted"] = tk.StringVar(win, self.v["include_delisted"].get())

            def refresh():
                state = "disabled" if edits["include_delisted"].get() == "1" else "normal"
                for key in ("min", "max"):
                    inputs[key].configure(state=state)

            tk.Checkbutton(body, text="包含退市合约", variable=edits["include_delisted"], command=refresh,
                           font=font(14, True), fg=INK, bg=WHITE, activebackground=WHITE).pack(anchor="w")
            refresh()
            label(body, "包含退市合约或指定交易对时，跳过当前成交额筛选。", 12, MUTED).pack(anchor="w")
        elif not local:
            label(body, "指定交易对后跳过成交额筛选。", 12, MUTED).pack(anchor="w")

        def apply():
            for key, value in edits.items():
                self.v[key].set(value.get().strip())
            if self.v[prefix + "start"].get():
                self.v[prefix + "days"].set(CUSTOM)
            elif self.v[prefix + "days"].get() == CUSTOM:
                self.v[prefix + "days"].set("全部" if local else "90")
            self.filter_summary()
            self.save()
            win.destroy()

        def close():
            if self.v[prefix + "days"].get() == CUSTOM and not self.v[prefix + "start"].get():
                self.v[prefix + "days"].set("全部" if local else "90")
            win.destroy()

        win.protocol("WM_DELETE_WINDOW", close)
        win.bind("<Escape>", lambda _: close())
        win.bind("<Return>", lambda _: apply())
        def reset():
            for key, value in edits.items():
                value.set("0" if key in ("min", "max", "include_delisted") else "")
            if futures:
                refresh()

        button(body, "确定", apply, True).pack(side="right")
        button(body, "恢复默认", reset).pack(side="left")

    def refresh_proxy(self):
        status = "已指定" if self.v["proxy"].get() else "环境" if proxy_environment()[0] else "默认"
        self.proxy_btn.configure(text=f"网络代理  ·  {status}")

    def proxy_settings(self):
        win = dialog(self.root, "网络代理", 510, 385)
        body = tk.Frame(win, bg=WHITE)
        body.pack(fill="both", expand=True, padx=24, pady=20)
        label(body, "HTTP 或 SOCKS5 代理地址", 15, INK, True).pack(anchor="w")
        value = tk.StringVar(win, self.v["proxy"].get())
        field = entry(body, value)
        field.pack(fill="x", ipady=8, pady=(9, 8))
        field.focus_set()
        label(body, "http://127.0.0.1:7890    或    socks5://127.0.0.1:1080", 13, MUTED).pack(anchor="w")
        label(body, "仅代理外网请求，本机和内网直连。请勿填写账号密码。", 13, MUTED).pack(anchor="w", pady=3)
        source = proxy_environment()[0]
        default = f"环境变量 {source}" if source else "系统网络设置"
        label(body, f"留空使用{default}。手填地址也遵循 no_proxy。", 13, MUTED).pack(anchor="w", pady=3)
        label(body, "可信 CA 证书（可选）", 15, INK, True).pack(anchor="w", pady=(14, 7))
        ca_file = tk.StringVar(win, self.v["ca_file"].get())
        row = tk.Frame(body, bg=WHITE)
        row.pack(fill="x")
        cert = entry(row, ca_file)
        cert.pack(side="left", expand=True, fill="x", ipady=8)

        def browse_ca():
            path = filedialog.askopenfilename(parent=win, title="选择可信 CA 证书",
                                               filetypes=[("CA 证书", "*.pem *.crt *.cer *.der"), ("所有文件", "*")])
            if path:
                ca_file.set(path)
                cert.xview_moveto(1)

        button(row, "浏览…", browse_ca).pack(side="left", padx=(10, 0))
        label(body, "仅选择已核实来源的 CA 证书。留空使用默认信任库。", 13, MUTED).pack(anchor="w", pady=(7, 3))
        label(body, "保存后从下一次联网任务起生效，包含定时更新。", 13, MUTED).pack(anchor="w")

        def apply():
            try:
                proxy = normalize_proxy(value.get())
                path = ca_file.get().strip()
                if path:
                    create_tls_context(path)
            except ValueError as exc:
                return messagebox.showerror("网络代理", str(exc), parent=win)
            self.v["proxy"].set(proxy)
            self.v["ca_file"].set(path)
            self.refresh_proxy()
            self.save()
            win.destroy()

        def reset():
            value.set("")
            ca_file.set("")

        button(body, "恢复默认", reset).pack(side="left")
        button(body, "保存", apply, True).pack(side="right")
        win.bind("<Return>", lambda _: apply())
        win.bind("<Escape>", lambda _: win.destroy())

    def log(self, line, clear=False):
        self.logs.configure(state="normal")
        if clear:
            self.logs.delete("1.0", "end")
        self.logs.insert("end", line + "\n")
        if int(self.logs.index("end-1c").split(".")[0]) > 1200:
            self.logs.delete("1.0", "201.0")
        self.logs.see("end")
        self.logs.configure(state="disabled")

    def fail(self, exc):
        messagebox.showerror("数据助手", str(exc), parent=self.root)

    def toggle_schedule(self):
        try:
            if self.schedule:
                self.plans.cancel(self.schedule["id"])
                self.plan_label.configure(text="●  正在关闭定时", fg=MINT)
                return
            job = prepare("update", self.values())
            try:
                at = datetime.strptime(self.v["clock"].get().strip(), "%H:%M").time()
            except ValueError:
                raise ValueError("请输入 24 小时制时间，例如 20:00。") from None
            self.save()
            plan = self.plans.start(job, next_run(datetime.now(BEIJING), at))
            self.show_schedule(plan)
            self.log(f"已开启定时更新，下次运行 {self.due:%Y-%m-%d %H:%M}（北京时间）。")
        except (ValueError, OSError) as exc:
            self.fail(exc)

    def show_schedule(self, state):
        plan = state if state and "code" not in state else None
        if plan == self.schedule and self.plan_id == state.get("id"):
            return
        self.plan_id = state.get("id")
        self.schedule = plan
        if plan:
            self.due = datetime.fromisoformat(plan["due"])
            self.plan_label.configure(text=f"●  每天 {self.due:%H:%M} 更新", fg=MINT)
        else:
            self.due = None
            self.plan_label.configure(text="●  定时更新未开启", fg="#9AB1C4")
            self.log("定时进程已中断，请重新开启。" if state.get("code") else "已关闭定时更新。")
        if state.get("error"):
            self.log(state["error"])
        if self.mode == "schedule":
            self.show("schedule")

    def resume(self):
        pending = self.v["pending"].get()
        initial = pending if pending and (Path(pending) / MANIFEST).is_file() else self.v["output"].get()
        path = filedialog.askdirectory(parent=self.root, initialdir=initial,
                                       title="选择未完成的下载子目录，沿用原日期、交易对及缓存")
        if path:
            self.start(resume=path)

    def start(self, preview=False, resume=None):
        if self.job:
            return
        try:
            job = prepare(self.mode, self.values(), preview, resume=resume)
            self.begin(self.jobs.start(job))
        except (ValueError, OSError) as exc:
            self.fail(exc)

    def begin(self, state):
        self.job_id = state["id"]
        self.log_offset = 0
        self.job = job = job_from(state)
        preview = job.preview
        if job.mode == "download" and not preview:
            self.v["pending"].set(str(job.dataset))
        self.proxy_btn.configure(state="disabled")
        self.save()
        for widget in self.form.winfo_children():
            self.disable(widget)
        self.stop_btn.pack(side="right")
        self.report_btn.configure(state="disabled")
        self.summary.pack_forget()
        self.stop_btn.configure(state="normal", text="停止")
        self.percent.configure(text="")
        self.status.configure(text="●  正在预览" if preview else "●  运行中", fg=ACCENT)
        self.bar.configure(mode="indeterminate")
        self.bar.start(15)
        self.log(f"{datetime.now():%H:%M:%S}    {PAGES[job.mode][0]}{' · 预览' if preview else ''}", True)
        self.log("关闭窗口后任务继续运行。需要取消时请点击「停止」。")

    def disable(self, parent):
        for widget in parent.winfo_children():
            if isinstance(widget, (tk.Entry, ttk.Button, ttk.Combobox)):
                widget.configure(state="disabled")
            else:
                self.disable(widget)

    def stop(self):
        try:
            self.jobs.cancel(self.job_id)
        except (OSError, ValueError) as exc:
            return self.fail(exc)
        self.stop_btn.configure(text="正在停止", state="disabled")
        self.log("已请求停止，正在等待当前文件处理完毕。已校验的缓存可以继续使用。")

    def finish(self, code):
        job, self.job = self.job, None
        self.proxy_btn.configure(state="normal")
        self.bar.stop()
        self.stop_btn.pack_forget()
        self.report_btn.configure(state="normal")
        if code == 0:
            msg, fg = ("预览完成" if job.preview else "已完成"), ACCENT
        elif code == -1:
            msg, fg = "已停止", MUTED
        elif code == 2:
            msg, fg = "需要检查", AMBER
        else:
            msg, fg = "执行失败", RED
        self.status.configure(text="●  " + msg, fg=fg)
        self.percent.configure(text="")
        self.bar.configure(mode="determinate", value=100 if code in (0, 2) else 0)
        if not job.preview and job.mode == "download" and (job.dataset / MANIFEST).is_file():
            self.log(f"可点「继续下载…」选择此目录恢复任务  {job.dataset}")
        if not job.preview and job.mode in ("download", "convert") and (job.dataset / "report.json").is_file():
            self.v["dataset"].set(str(job.dataset))
            if job.mode == "download" and not (job.dataset / MANIFEST).exists():
                self.v["pending"].set("")
            self.save()
        self.show(self.mode)

    def sync_worker(self):
        self.show_schedule(self.plans.status())
        state = self.jobs.status()
        if not state:
            return
        if self.job_id != state["id"]:
            if "code" in state and read(self.jobs.seen) == state["id"]:
                return
            if self.job:
                self.bar.stop()
            self.begin(state)
        if not self.job:
            return
        if state.get("started"):
            lines, self.log_offset, caught_up = self.jobs.progress(self.log_offset)
            for line in lines:
                self.queue.put(("log", line))
            if not caught_up:
                return
        if "code" in state:
            if state.get("error") or state.get("interrupted"):
                self.log(state.get("error") or "任务进程已中断。")
            self.queue.put(("done", state["code"]))

    def poll(self):
        try:
            if self.queue.empty():
                self.sync_worker()
        except (ValueError, OSError) as exc:
            self.log(f"无法读取后台任务  {exc}")
        lines = []
        for _ in range(100):
            try:
                event, data = self.queue.get_nowait()
            except Empty:
                break
            if event == "done":
                self.finish(data)
                try:
                    write(self.jobs.seen, self.job_id)
                except OSError as exc:
                    self.log(f"无法保存阅读状态  {exc}")
                break
            if event == "folder_error":
                self.fail(data)
                continue
            if re.match(r"^(spot|futures) \| UTC ", data):
                market, interval, count = data.split(" | ")
                market = "现货" if market == "spot" else "U 本位合约"
                self.summary.configure(text=f"{market}     {interval}     {count}")
                self.summary.pack(before=self.pane, padx=20, pady=(7, 0), anchor="w")
            if data.startswith("预计新增磁盘占用约 "):
                size = data.split("，")[0].removeprefix("预计新增磁盘占用约 ")
                self.summary.configure(text=self.summary.cget("text") + f"     约 {size}")
            lines.append(data)
            match = re.match(r"^\[(\d+)/(\d+)\]", data)
            if match:
                done, total = map(int, match.groups())
                value = done * 100 / max(total, 1)
                if str(self.bar["mode"]) != "determinate":
                    self.bar.stop()
                self.bar.configure(mode="determinate", value=value)
                self.percent.configure(text=f"{done} / {total}   {value:.0f}%")
        if lines:
            self.log("\n".join(lines))
        now = datetime.now(BEIJING)
        self.clock.configure(text=f"北京时间   {now:%H:%M:%S}")
        self.root.after(350, self.poll)

    def dataset(self):
        path = self.v["dataset"].get().strip()
        try:
            dataset = folder(path, "已有数据集")
            if (dataset / "report.json").is_file():
                return dataset
        except (OSError, ValueError):
            pass
        selected = filedialog.askdirectory(parent=self.root, title="选择包含 report.json 的数据集")
        if not selected:
            return
        dataset = Path(selected)
        if not (dataset / "report.json").is_file():
            self.fail("找不到 report.json，请选择已下载完成的 Qlib 子目录。")
            return
        self.v["dataset"].set(str(dataset))
        self.save()
        return dataset

    def open_folder(self):
        selected = self.v["dataset"].get().strip()
        try:
            if self.job and not self.job.preview:
                target = self.job.dataset
            else:
                target = folder(selected or self.v["output"].get(), "数据目录")
            if not target.is_dir():
                return self.fail("目录还未生成，请先选择已有数据集或完成下载。")
        except (OSError, ValueError) as exc:
            return self.fail(exc)

        def reveal():
            try:
                reveal_folder(target)
            except OSError as exc:
                self.queue.put(("folder_error", str(exc)))
        Thread(target=reveal, daemon=True).start()

    def report(self):
        path = self.dataset()
        if not path:
            return
        try:
            files = [path / name for name in ("report.json", "audit.json", "last_failed_update.json")]
            source = max((p for p in files if p.is_file()), key=lambda p: p.stat().st_mtime_ns)
            report = json.loads(source.read_text(encoding="utf-8"))
            rows = report["symbols"]
            if not isinstance(rows, list) or any(not isinstance(r, dict) for r in rows):
                raise ValueError("报告格式不正确")
        except (ValueError, KeyError, TypeError, OSError) as exc:
            return self.fail(exc)
        report_window(self.root, source, report)

    def close(self):
        self.save()
        self.root.destroy()


def report_window(parent, source, report):
    win = dialog(parent, "数据质量报告", 840, 540)
    win.minsize(730, 440)
    body = tk.Frame(win, bg=WHITE)
    body.pack(fill="both", expand=True, padx=22, pady=18)
    rows = report["symbols"]
    failed = source.name == "last_failed_update.json"
    label(body, "最近更新失败 · 未发布" if failed else "数据质量报告", 20, RED if failed else INK, True).pack(anchor="w")
    label(body, f"{report.get('start_utc', '')} 至 {report.get('end_utc', '')} UTC    ·    {len(rows)} 个交易对"
          f"    ·    {source.parent.name} / {source.name}", 13, MUTED).pack(anchor="w", pady=(5, 8))
    controls = tk.Frame(body, bg=WHITE)
    controls.pack(fill="x", pady=(0, 9))
    label(controls, "搜索交易对", 13, MUTED).pack(side="left")
    query, issues = tk.StringVar(win), tk.BooleanVar(win)
    search = entry(controls, query)
    search.configure(width=18)
    search.pack(side="left", padx=9, ipady=5)
    tk.Checkbutton(controls, text="只看异常或待核实", variable=issues, font=font(13),
                   bg=WHITE, fg=INK, activebackground=WHITE).pack(side="left")
    count = label(controls, "", 13, MUTED)
    count.pack(side="right")
    table = tk.Frame(body, bg=WHITE)
    table.pack(fill="both", expand=True)
    keys = ("symbol", "status", "rows", "pre_listing_minutes", "unverified_minutes",
            "unverified_tail_minutes", "missing_minutes")
    tree = ttk.Treeview(table, columns=keys, show="headings", selectmode="browse", height=6)
    for key, title, width in zip(keys, ("交易对", "状态", "记录数", "上线前 (分)", "起点待核实", "终点待核实", "缺口 (分)"),
                                 (145, 105, 85, 90, 90, 90, 80)):
        tree.heading(key, text=title)
        tree.column(key, width=width, anchor="center")
    tree.tag_configure("issue", foreground=AMBER)
    tree.tag_configure("error", foreground=RED)
    scroll = ttk.Scrollbar(table, command=tree.yview)
    tree.configure(yscrollcommand=scroll.set)
    scroll.pack(side="right", fill="y")
    tree.pack(side="left", expand=True, fill="both")
    details = tk.Text(body, height=3, font=font(13), bg=BG, fg=INK, relief="flat", wrap="word", padx=9, pady=7)
    details.pack(fill="x", pady=(10, 0))

    def detail(_=None):
        text = "选择一行查看缺口时段或错误信息。旧版报告请先执行完整性检查。"
        if tree.selection():
            item = rows[int(tree.selection()[0])]
            gaps = item.get("gaps", [])
            text = item.get("error") or "\n".join(
                f"{g['start_utc']} 至 {g['end_utc']} UTC   ·   {g['minutes']} 分钟"
                + (f"   ·   接口有记录 {g['found_at_source']} 分钟" if "found_at_source" in g else "")
                + (f"   ·   {g['source_error']}" if g.get("source_error") else "") for g in gaps
            ) or (f"实际起止    {item.get('first', '—')} 至 {item.get('last', '—')} UTC"
                  if "status" in item else "旧版报告，请先执行完整性检查，以区分上线前空白与缺口。")
            if item.get("delivery_utc"):
                text += f"\n交割时间 {item['delivery_utc']}，排除交割后 {item['post_delivery_minutes']} 分钟"
            elif item.get("archive_end"):
                text += f"\n最后归档日 {item['archive_end']} UTC，未确认实际交割时间"
        details.configure(state="normal")
        details.delete("1.0", "end")
        details.insert("end", text)
        details.configure(state="disabled")

    def refresh(*_):
        tree.delete(*tree.get_children())
        for i, row in enumerate(rows):
            status = row.get("status", "error" if row.get("error") else "legacy")
            problem = status not in ("complete", "not_listed", "delivered")
            if (issues.get() and not problem) or query.get().strip().upper() not in row.get("symbol", ""):
                continue
            values = [row.get("symbol"), LABELS.get(status, "旧版待检查"), row.get("rows", "—")]
            values += [row.get(k, "—") if status != "legacy" else "—" for k in keys[3:]]
            tag = "error" if status == "error" else "issue" if problem else "ok"
            tree.insert("", "end", iid=str(i), values=values, tags=(tag,))
        count.configure(text=f"显示 {len(tree.get_children())} 条")
        detail()
    query.trace_add("write", refresh)
    issues.trace_add("write", refresh)
    tree.bind("<<TreeviewSelect>>", detail)
    refresh()


if __name__ == "__main__":
    try:
        window = tk.Tk()
    except tk.TclError as error:
        raise SystemExit(f"无法启动 Tk 窗口，请检查桌面图形会话及 Tk 安装。\n{error}") from error
    try:
        Assistant(window)
        window.mainloop()
    except Exception as error:
        messagebox.showerror("启动失败", str(error), parent=window)
        raise
