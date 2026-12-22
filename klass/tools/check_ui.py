"""Окно преподавателя с подставными данными: снимки и ошибки вёрстки. Запуск: python tools/check_ui.py ПАПКА_СНИМКОВ"""
import json, pathlib, sys, time
from playwright.sync_api import sync_playwright

root = pathlib.Path(__file__).parent.parent
out = pathlib.Path(sys.argv[1]); out.mkdir(parents=True, exist_ok=True)
now = int(time.time() * 1000)
tech = dict(battery=78, plugged=True, wifi=82, disk=61, ram=48, cpu=12, windows="Windows 10 Pro 22H2", name="PC", mac="")
state = dict(client="0.3", ver=1, session="ok", issues=[], pending=[], notes=[], app="Code", domain="example.org", control="", left=0, need="", asks=[], events=[], sites=["example.org", "docs.example.org"], blocked=["cdn.example.net"], tech=tech, vol=40, muted=False, mons=2, tabs=2)
def seat(n, status="Готово", online=True, alias="", bound=True, **s):
    return dict(seat=n, alias=alias, bound=bound, online=online, synced=True, status=status, rtt=14, needAt=now - 60000, extra=10 if n == 2 else 0, name="Ученик %d" % n if online else "", absent=False, state={**state, **s} if online else None)
seats = [seat(1, alias="Окно, первый ряд"), seat(2), seat(3, need="Нужна помощь", asks=["video.example.net"]),
         seat(4, "Ограничения неполные", issues=["Брандмауэр Windows выключен. Посторонние программы могут обойти сетевой фильтр."]),
         seat(5, control="help"), seat(6, "Нет входа", session="nologin"), seat(7, "Экран заблокирован", session="locked"), seat(8, "Нет связи", online=False)]
rule = lambda i, **k: dict(id=i, kind="site", effect="block", scope="seat", match="domain", target="games.example.org", until=now + 3600000, seats=[3]) | k
data = dict(now=now, user="t", lesson=dict(id="l", profile="Контрольная", teacher="t", ends=now + 2880000, strict=True), control=0, seats=seats,
            rules=[rule("a"), rule("b", kind="app", target="calc", scope="lesson", seats=list(range(1, 9)))],
            cfg=dict(templates=[dict(name=x, minutes=45, strict=x == "Контрольная", netoff=False, appsonly=False, noclip=False, attention=False, allow=[], block=[], cats=["Игры"], apps=["steam"], open=[], launch=[]) for x in ("Свободный урок", "Практика", "Контрольная")],
              cats=[dict(name=x, sites=["example.org", "a.example.org"]) for x in ("Игры", "Социальные сети", "Искусственный интеллект", "Калькуляторы")], groups=[dict(name="Группа А", students={"1": "Ученик 1"}, template="Практика", days=[1, 3], time="10:00")],
              phrases=["Вернись к заданию", "Сохрани свою работу"], active="Группа А", absent=[], order=list(range(1, 9))),
            undo=True, demo=None, version="0.3", kit=True, poll=dict(id="p", q="Всё понятно в задании 4?", opts=["Да", "Частично", "Нет"], seats=[1, 2, 3, 5], votes={"1": 1, "2": 3, "3": 1}), jobs=[dict(id="1", seat=1, name="Проект/main.py", done=4, total=10, state="идёт", note=""), dict(id="2", seat=2, name="Задание.docx", done=1, total=1, state="готово", note="")],
            apps=[dict(id="calc", title="Калькулятор"), dict(id="chrome", title="Google Chrome", browser=True), dict(id="steam", title="Steam")])
idle = data | dict(lesson=None, rules=[], seats=[seat(1), *(seat(n, "Не подключено", False, bound=False) for n in range(2, 9))])
tabs = [dict(id=1, host="example.org", title="Задание 4. Циклы", active=True), dict(id=2, host="games.example.org", title="Игры онлайн", active=False)]
procs = [dict(key="vscode", title="Visual Studio Code", active=True, min=False), dict(key="exe:player.exe", title="Проигрыватель", active=False, min=True)]
CHECK = """() => { const bad = [];
 if (document.documentElement.scrollWidth > innerWidth) bad.push('горизонтальный скролл');
 for (const e of document.querySelectorAll('button,h1,h2,strong,.st')) { if (!e.offsetParent || e.matches('.scr')) continue;
   if (e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline') bad.push('обрезано: ' + e.textContent);
   const p = e.closest('.seat'); if (p && e.getBoundingClientRect().bottom > p.getBoundingClientRect().bottom + 1) bad.push('вне карточки: ' + e.textContent); }
 for (const e of document.querySelectorAll('.acts')) if (e.scrollWidth > e.clientWidth + 1) bad.push('кнопки карточки не помещаются');
 for (const e of document.querySelectorAll('[hidden]')) if (e.getClientRects().length) bad.push('скрытое видно: ' + e.textContent.slice(0, 30));
 for (const e of document.querySelectorAll('li span')) if (e.clientWidth < 130) bad.push('узкий текст: ' + e.textContent);
 return bad; }"""
failed, num = False, 0
part, parts = map(int, sys.argv[2].split("/")) if len(sys.argv) > 2 else (0, 1)  # 0/3 1/3 2/3 — части для параллельного запуска
with sync_playwright() as p:
    b = p.chromium.launch(channel="msedge")
    def shot(name, w, h, d=data, act=None, scheme="light", setup=None):
        global failed, num
        num += 1
        if num % parts != part: return
        pg = b.new_page(viewport=dict(width=w, height=h), color_scheme=scheme); pg.set_default_timeout(5000)
        errs = []; pg.on("pageerror", lambda e: errs.append(str(e)))
        frame = b.new_page(viewport=dict(width=1280, height=720)); frame.set_content("<body style='background:#2b4d6b;color:#fff;font:60px Segoe UI'>Экран ученика"); jpg = frame.screenshot(type="jpeg"); frame.close()
        def api(r):
            u = r.request.url
            if "/frame" in u: return r.fulfill(body=jpg, content_type="image/jpeg")
            if "/state" in u: return r.fulfill(json=d | dict(now=int(time.time() * 1000)))
            if "/cmd" in u:
                q = r.request.post_data_json
                return r.fulfill(json={str(n): dict(id="", status="Применено", data=tabs if q["type"] == "listTabs" else procs if q["type"] == "listApps" else None) for n in q["seats"]})
            if "/session" in u: return r.fulfill(json=dict(setup=setup, version="0.3") if setup is not None else dict(user="Преподаватель", admin=True, setup=False))
            if "/sources" in u: return r.fulfill(json=dict(wins=[dict(id=1, title="Урок 4. Циклы.pptx: очень длинное название презентации для проверки списка"), dict(id=2, title="Visual Studio Code")], mons=2))
            if "/kit" in u: return r.fulfill(json=dict(dir="C:/x", code="ABCD-EFGH-JKLM-NPQR-STUV-WXYZ"))
            if "/api/poll" in u: return r.fulfill(json={})
            if "/users" in u: return r.fulfill(json=[dict(name="Преподаватель", admin=True), dict(name="Второй", admin=False)])
            r.fulfill(json={})
        pg.route("**/api/**", api)
        pg.route("http://klass.test/", lambda r: r.fulfill(body=(root / "ui/index.html").read_text("utf8"), content_type="text/html"))
        pg.goto("http://klass.test/#x"); pg.wait_for_selector(".seat" if setup is None else "#dlg[open]")
        try:
            if act: act(pg)
        except Exception as e: errs.append(str(e)[:300])
        pg.wait_for_timeout(700)
        pg.screenshot(path=str(out / f"{name}.png"))
        r = errs + pg.evaluate(CHECK)
        if w == 1366 and pg.evaluate("document.documentElement.scrollHeight>innerHeight"): r.append("вертикальный скролл")
        failed |= bool(r); print(name, r or "ok"); pg.close()
    panel = lambda pg: pg.locator(".seat").nth(2).get_by_role("button", name="Подробно").click()
    shot("1366-урок", 1366, 768)
    shot("1366-панель-тёмная", 1366, 768, act=panel, scheme="dark")
    shot("1440-ограничить", 1440, 900, act=lambda pg: pg.locator(".seat").nth(1).get_by_role("button", name="Ограничить").click())
    shot("1440-начать", 1440, 900, idle, lambda pg: pg.get_by_role("button", name="Подготовить класс").click())
    shot("1440-управление", 1440, 900, act=lambda pg: (pg.locator(".seat").nth(4).get_by_role("button", name="Помочь").click(), pg.get_by_role("button", name="Совместная помощь").click()))
    menu = lambda item: lambda pg: (pg.get_by_role("button", name="Меню").click(), pg.get_by_role("menuitem", name=item).click())
    setting = lambda t: lambda pg: (menu("Настройки")(pg), pg.get_by_role("button", name=t, exact=True).click())
    pick = lambda pg: pg.get_by_role("button", name="Выбрать всех").click()
    shot("1366-первый-запуск", 1366, 768, setup=True)
    shot("1366-меню-места", 1366, 768, act=lambda pg: pg.locator(".seat").nth(1).click(button="right", position=dict(x=20, y=60)))
    shot("1366-события", 1366, 768, act=lambda pg: pg.get_by_role("button", name="События").click())
    shot("1366-сценарий", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Сценарий").click())
    shot("1366-файлы-тёмная", 1366, 768, act=menu("Файлы и работы"), scheme="dark")
    shot("1366-группы", 1366, 768, act=lambda pg: (setting("Группы")(pg), pg.get_by_role("button", name="Изменить").first.click()))
    shot("375-настройки", 375, 812, act=setting("Категории"))
    shot("375-вход", 375, 812, setup=False)
    shot("1366-выбраны", 1366, 768, act=pick)
    shot("1366-показ", 1366, 768, act=lambda pg: (pick(pg), pg.get_by_role("button", name="Показать экран").click()))
    shot("1366-установщик", 1366, 768, act=menu("Установщик для учеников"))
    shot("1366-опрос", 1366, 768, act=lambda pg: (menu("Опрос")(pg), pg.get_by_label("Вопрос").fill("Всё понятно?")))
    shot("1366-ответы-тёмная", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Ответы").click(), scheme="dark")
    shot("1440-обновление", 1440, 900, d=idle | dict(seats=[seat(1, client="0.2", tech=tech), *idle["seats"][1:]]), act=lambda pg: pg.get_by_role("button", name="Меню").click())
    shot("375-сценарий", 375, 812, act=lambda pg: (pg.get_by_role("button", name="Сценарий").click(), pg.get_by_text("Закрыть флешки").scroll_into_view_if_needed()))
    shot("375-ответы", 375, 812, act=lambda pg: pg.get_by_role("button", name="Ответы").click())
    shot("375-урок", 375, 812)
    shot("375-панель", 375, 812, act=lambda pg: (panel(pg), pg.locator("#panel").scroll_into_view_if_needed()))
    b.close()
sys.exit(failed)
