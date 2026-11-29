import json
from concurrent.futures import ThreadPoolExecutor
import os
import settings
import queue
import threading
from datetime import date
from pathlib import Path
from tkinter import Tk, filedialog

from playwright.sync_api import sync_playwright
from cnki import collect
from core import assess, eligible, load_catalog, model, new_path, save

ROOT = Path(__file__).resolve().parent
FRONT = ROOT / "ui.html"


class Workspace:
    def __init__(self):
        self.events = queue.Queue()
        self.resume = threading.Event()
        self.busy = False
        self.output = None

    def emit(self, kind, value):
        self.events.put({"kind": kind, "value": value})

    def run(self, action, data):
        if self.busy:
            raise ValueError("请等待当前任务完成")
        topic = data["topic"].strip()
        if not topic:
            raise ValueError("请填写研究主题")
        key = data["key"].strip() or settings.read_key() or os.getenv("DEEPSEEK_API_KEY", "")
        def ask(instruction, content):
            return model(data["model"], key, instruction, content)

        def plan():
            result = ask("分析对象、变量、同义词，生成2至6组知网普通主题搜索词，每组用空格连接词语。返回 queries 字符串数组", topic)
            qs = result.get("queries")
            if not isinstance(qs, list) or not qs or not all(isinstance(q,str) and q.strip() for q in qs):
                raise ValueError("模型未返回有效检索词")
            self.emit("queries", "\n".join(qs))
            self.emit("status", "检索词已生成，可编辑后开始检索。")

        if action == "search":
            qs = list(dict.fromkeys(q.strip() for q in data["queries"].splitlines() if q.strip()))
            start, end, limit = (int(data[k]) for k in ("start","end","limit"))
            if not qs or not 1000 <= start <= end <= 9999 or limit < 1:
                raise ValueError("请检查检索词、年份范围和采集篇数")
            if data["format"] not in ("xlsx","csv"):
                raise ValueError("请选择 Excel 或 CSV")
            catalog = load_catalog(data["catalog"])
            folder = Path(data["folder"])
            folder.mkdir(parents=True,exist_ok=True)
            path = new_path(folder,topic,data["format"])
            levels = set(data["levels"])

        def search():
            rows = []
            meta = {"主题":topic,"检索词":" / ".join(qs),"年份":f"{start}—{end}",
                    "等级":"、".join(sorted(levels)),"状态":"进行中"}
            def pause(message):
                self.resume.clear()
                self.emit("pause", message)
                self.resume.wait()
            checkpoint = path.with_suffix(".jsonl")
            with checkpoint.open("x", encoding="utf-8") as journal:
                def receive(row):
                    journal.write(json.dumps(row, ensure_ascii=False) + "\n")
                    journal.flush()

                try:
                    meta["状态"] = collect(qs, limit, pause, lambda m: self.emit("status", m), receive)
                except Exception as exc:
                    meta["状态"] = "采集中断：" + str(exc)

            with checkpoint.open(encoding="utf-8") as journal:
                for line in journal:
                    row = json.loads(line)
                    if eligible(row, start, end, catalog, levels):
                        rows.append(row)

            def screen(row):
                assess(row, topic, ask)

            with ThreadPoolExecutor(max_workers=3) as pool:
                for offset in range(0, len(rows), 3):
                    self.emit("status", f"摘要筛选中，已完成 {offset}/{len(rows)} 篇")
                    batch = rows[offset:offset + 3]
                    list(pool.map(screen, batch))
                    self.emit("count", offset + len(batch))
            save(path, rows, meta)
            if not meta["状态"].startswith("采集中断"):
                checkpoint.unlink(missing_ok=True)
            self.output = path
            self.emit("file",path.name)
            self.emit("status",f'{meta["状态"]}，已保存 {len(rows)} 篇。')

        def worker():
            try:
                (plan if action == "plan" else search)()
            except Exception as exc:
                self.emit("status",str(exc))
            finally:
                self.busy = False
                self.emit("done",None)
        self.busy = True
        threading.Thread(target=worker,daemon=True).start()

    def dispatch(self, source, action, data=None):
        if source["frame"] != source["page"].main_frame or source["frame"].url != FRONT.as_uri():
            raise ValueError("页面来源无效")
        if action == "init":
            prefs = settings.preferences()
            return dict(end=date.today().year, folder=prefs.get("folder") or str(Path.home()/"Documents"/"知网检索结果"),
                        catalog=prefs.get("catalog") or str(ROOT/"期刊目录.csv"), models=settings.MODELS,
                        model=prefs.get("model", settings.MODELS[0]), savedKey=bool(settings.read_key()),
                        envKey=bool(os.getenv("DEEPSEEK_API_KEY")))
        if action == "settings":
            settings.store(data, str(ROOT/"期刊目录.csv"))
            return
        if action in ("plan","search"):
            self.run(action,data)
        elif action == "events":
            events = []
            while not self.events.empty():
                events.append(self.events.get_nowait())
            return events
        elif action == "resume":
            self.resume.set()
        elif action == "open" and self.output:
            os.startfile(self.output)
        elif action in ("folder","catalog"):
            root = Tk()
            root.withdraw()
            root.attributes("-topmost",True)
            try:
                return filedialog.askdirectory(parent=root) if action=="folder" else filedialog.askopenfilename(parent=root,filetypes=[("CSV","*.csv")])
            finally:
                root.destroy()


def main():
    with sync_playwright() as pw:
        ctx = pw.chromium.launch_persistent_context("",channel="msedge",headless=False,no_viewport=True,
              args=["--app="+FRONT.as_uri(),"--window-size=1160,830"])
        page = ctx.pages[0] if ctx.pages else ctx.new_page()
        page.expose_binding("desktop",Workspace().dispatch)
        page.goto(FRONT.as_uri())
        page.wait_for_event("close",timeout=0)


if __name__=="__main__":
    from playwright.sync_api import Error
    try:
        main()
    except Error as exc:
        if "closed" not in str(exc).lower(): raise
