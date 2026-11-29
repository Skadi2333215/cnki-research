from urllib.parse import urljoin, urlsplit, parse_qs
import re
import time
from playwright.sync_api import sync_playwright

HOME = "https://kns.cnki.net/kns8s/defaultresult/index"
LINKS = "table.result-table-list td.name a.fz14, table.result-table-list td.name a[href*='abstract'], .result-table-list .name a[href*='detail']"


def gated(page):
    return ("验证" in page.title() or "/verify" in page.url or
            page.locator("iframe[src*='/verify']:visible").count() > 0 or
            any(t in page.locator("body").inner_text()[:800] for t in ("请完成安全验证","请先登录后继续","请拖动滑块")))


def ready(page, pause, selector, empty=False):
    deadline = time.monotonic() + 25
    while time.monotonic() < deadline:
        if gated(page) or "login.cnki" in page.url:
            pause("请在知网窗口完成验证或登录，再点击继续")
            deadline = time.monotonic() + 25
        elif page.locator(selector).first.is_visible():
            return True
        elif empty and re.search("暂无数据|未检索到|未找到相关|没有找到相关", page.locator("body").inner_text()):
            return False
        else:
            page.wait_for_timeout(350)
    raise RuntimeError("未识别知网页面，已保留本次进度：" + page.url)


def first_text(page, selector):
    loc = page.locator(selector).first
    return loc.inner_text().strip() if loc.count() else ""


def identity(url):
    q = {k.lower():v[0].upper() for k,v in parse_qs(urlsplit(url).query).items()}
    return (q.get("dbcode",""), q["filename"]) if q.get("filename") else url


def read_abstract(page, pause):
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        if gated(page) or "login.cnki" in page.url:
            pause("请在知网窗口完成验证或登录，再点击继续")
            deadline = time.monotonic() + 10
            continue
        for frame in page.frames:
            if not (urlsplit(frame.url).hostname or "").endswith(".cnki.net"):
                continue
            abstract = frame.evaluate("""() => {
                for (const el of document.querySelectorAll(
                    '#ChDivSummary,.abstract-text,.abstract .text,meta[name="citation_abstract"],meta[name="DC.Description" i]'
                )) {
                    const text = (el.content || el.innerText || '').trim();
                    if (text) return text;
                }
                const lines = (document.body?.innerText || '').split(/\\n/).map(s => s.trim()).filter(Boolean);
                for (let i = 0; i < lines.length; i++) {
                    const match = lines[i].match(/^摘\\s*要\\s*[：:]\\s*(.*)$/);
                    if (match && match[1]) return match[1];
                }
                return '';
            }""")
            if abstract:
                return abstract
        page.wait_for_timeout(350)
    return ""


def collect(queries, limit, pause, notify, receive, *, setup_context=None, visible=True):
    seen = set()
    with sync_playwright() as pw:
        browser = pw.chromium.launch(channel="msedge", headless=not visible)
        ctx = browser.new_context()
        if setup_context:
            setup_context(ctx)
        results, detail = ctx.new_page(), ctx.new_page()
        for query in queries:
            notify("检索：" + query)
            results.bring_to_front()
            results.goto(HOME, wait_until="domcontentloaded")
            search = "#txt_search:visible, input.search-input:visible, input[placeholder*='检索']:visible"
            ready(results, pause, search)
            field = results.locator(search).first
            field.fill(query)
            field.press("Enter")
            while ready(results, pause, LINKS, empty=True):
                links = results.locator(LINKS).evaluate_all("els => els.map(a=>({url:a.href,title:a.innerText.trim(),cells:Array.from(a.closest('tr').cells,c=>[c.className,c.innerText.trim()])}))")
                for link in links:
                    url = urljoin(results.url, link["url"])
                    if not (urlsplit(url).hostname or "").endswith(".cnki.net") or identity(url) in seen:
                        continue
                    cells = dict(link["cells"])
                    detail.bring_to_front()
                    response = detail.goto(url, wait_until="domcontentloaded", referer=results.url)
                    if response and response.status in (401, 403, 429) and not gated(detail):
                        raise RuntimeError(f"知网限制访问（{response.status}）")
                    abstract = read_abstract(detail, pause)
                    date = cells.get("date","") or first_text(detail,".top-tip")
                    year = re.search(r"(?:19|20)\d{2}",date)
                    receive(dict(题名=link["title"], 作者=cells.get("author",""), 期刊=cells.get("source",""),
                                 年份=year[0] if year else "", 摘要=abstract, 来源="中国知网", 详情链接=url,
                                 关键词=first_text(detail,".keywords, .keyword").removeprefix("关键词：").strip()))
                    seen.add(identity(url))
                    if len(seen) >= limit:
                        return "达到本次采集上限"
                results.bring_to_front()
                more = results.locator("#PageNext:visible, a:visible").filter(has_text=re.compile("^下一页$")).first
                if not more.count() or more.get_attribute("disabled") is not None or "disabled" in (more.get_attribute("class") or ""):
                    break
                previous = results.locator(LINKS).first.get_attribute("href")
                more.click()
                for _ in range(60):
                    if gated(results):
                        pause("请在知网窗口完成验证，再点击继续")
                    first = results.locator(LINKS).first
                    if first.count() and first.get_attribute("href") != previous:
                        break
                    results.wait_for_timeout(300)
                else:
                    raise RuntimeError("未确认翻页成功，本次检索暂停结束")
        return "完成"
