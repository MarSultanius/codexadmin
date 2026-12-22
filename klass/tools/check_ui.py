"""Окно преподавателя с подставными данными: снимки и ошибки вёрстки. Запуск: python tools/check_ui.py ПАПКА_СНИМКОВ"""
import json, pathlib, sys, time
from playwright.sync_api import sync_playwright

root = pathlib.Path(__file__).parent.parent
out = pathlib.Path(sys.argv[1]); out.mkdir(parents=True, exist_ok=True)
now = int(time.time() * 1000)
state = dict(client="0.1-pilot", ver=1, session="ok", issues=[], pending=[], app="Code", domain="example.org", control="", left=0, hand=False, asks=[])
def seat(n, status="Готово", online=True, alias="", bound=True, **s):
    return dict(seat=n, alias=alias, bound=bound, online=online, synced=True, status=status, state={**state, **s} if online else None)
seats = [seat(1, alias="Окно, первый ряд"), seat(2), seat(3, hand=True, asks=["video.example.net"]),
         seat(4, "Ограничения неполные", issues=["Расширение в Edge не отвечает. Проверьте, что оно включено."]),
         seat(5, control="help"), seat(6, "Нет входа", session="nologin"), seat(7, "Экран заблокирован", session="locked"), seat(8, "Нет связи", online=False)]
rule = lambda i, **k: dict(id=i, kind="site", effect="block", scope="seat", match="domain", target="games.example.org", until=now + 3600000, seats=[3]) | k
data = dict(now=now, user="t", lesson=dict(id="l", profile="Контрольная", teacher="t", ends=now + 2880000, strict=True), control=0, seats=seats,
            rules=[rule("a"), rule("b", kind="app", target="calc", scope="lesson", seats=list(range(1, 9)))],
            apps=[dict(id="calc", title="Калькулятор"), dict(id="chrome", title="Google Chrome", browser=True), dict(id="steam", title="Steam")])
idle = data | dict(lesson=None, rules=[], seats=[seat(1), *(seat(n, "Не подключено", False, bound=False) for n in range(2, 9))])
tabs = [dict(id=1, host="example.org", title="Задание 4. Циклы", active=True), dict(id=2, host="games.example.org", title="Игры онлайн", active=False)]
CHECK = """() => { const bad = [];
 if (document.documentElement.scrollWidth > innerWidth) bad.push('горизонтальный скролл');
 for (const e of document.querySelectorAll('button,h1,h2,strong,.st')) { if (!e.offsetParent || e.matches('.scr')) continue;
   if (e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline') bad.push('обрезано: ' + e.textContent);
   const p = e.closest('.seat'); if (p && e.getBoundingClientRect().bottom > p.getBoundingClientRect().bottom + 1) bad.push('вне карточки: ' + e.textContent); }
 for (const e of document.querySelectorAll('.acts')) if (e.scrollWidth > e.clientWidth + 1) bad.push('кнопки карточки не помещаются');
 for (const e of document.querySelectorAll('[hidden]')) if (e.getClientRects().length) bad.push('скрытое видно: ' + e.textContent.slice(0, 30));
 for (const e of document.querySelectorAll('li span')) if (e.clientWidth < 130) bad.push('узкий текст: ' + e.textContent);
 return bad; }"""
failed = False
with sync_playwright() as p:
    b = p.chromium.launch(channel="msedge")
    def shot(name, w, h, d=data, act=None, scheme="light"):
        global failed
        pg = b.new_page(viewport=dict(width=w, height=h), color_scheme=scheme)
        errs = []; pg.on("pageerror", lambda e: errs.append(str(e)))
        frame = b.new_page(viewport=dict(width=1280, height=720)); frame.set_content("<body style='background:#2b4d6b;color:#fff;font:60px Segoe UI'>Экран ученика"); jpg = frame.screenshot(type="jpeg"); frame.close()
        def api(r):
            u = r.request.url
            if "/frame" in u: return r.fulfill(body=jpg, content_type="image/jpeg")
            if "/state" in u: return r.fulfill(json=d | dict(now=int(time.time() * 1000)))
            if "/cmd" in u:
                q = r.request.post_data_json
                return r.fulfill(json={str(n): dict(id="", status="Применено", data=tabs if q["type"] == "listTabs" else None) for n in q["seats"]})
            r.fulfill(json={})
        pg.route("**/api/**", api)
        pg.route("http://klass.test/", lambda r: r.fulfill(body=(root / "ui/index.html").read_text("utf8"), content_type="text/html"))
        pg.goto("http://klass.test/#x"); pg.wait_for_selector(".seat")
        if act: act(pg)
        pg.wait_for_timeout(700)
        pg.screenshot(path=str(out / f"{name}.png"))
        r = errs + pg.evaluate(CHECK)
        if w == 1366 and pg.evaluate("document.documentElement.scrollHeight>innerHeight"): r.append("вертикальный скролл")
        failed |= bool(r); print(name, r or "ok"); pg.close()
    panel = lambda pg: pg.locator(".seat").nth(2).get_by_role("button", name="Вкладки").click()
    shot("1366-урок", 1366, 768)
    shot("1366-панель-тёмная", 1366, 768, act=panel, scheme="dark")
    shot("1440-ограничить", 1440, 900, act=lambda pg: pg.locator(".seat").nth(1).get_by_role("button", name="Ограничить").click())
    shot("1440-начать", 1440, 900, idle, lambda pg: pg.get_by_role("button", name="Начать урок").click())
    shot("1440-управление", 1440, 900, act=lambda pg: (pg.locator(".seat").nth(4).get_by_role("button", name="Помочь").click(), pg.get_by_role("button", name="Совместная помощь").click()))
    shot("375-урок", 375, 812)
    shot("375-панель", 375, 812, act=lambda pg: (panel(pg), pg.locator("#panel").scroll_into_view_if_needed()))
    b.close()
sys.exit(failed)
