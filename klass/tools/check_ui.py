"""Окно преподавателя с подставными данными: снимки и ошибки вёрстки. Запуск: python tools/check_ui.py ПАПКА_СНИМКОВ"""
import json, pathlib, sys, time
from playwright.sync_api import sync_playwright

root = pathlib.Path(__file__).parent.parent
out = pathlib.Path(sys.argv[1]); out.mkdir(parents=True, exist_ok=True)
now = int(time.time() * 1000)
tech = dict(battery=78, plugged=True, wifi=82, disk=61, ram=48, cpu=12, windows="Windows 10 Pro 22H2", name="PC", mac="")
state = dict(client="0.4", ver=1, session="ok", issues=[], pending=[], notes=[], app="Code", domain="example.org", control="", need="", asks=[], events=[], sites=["example.org", "docs.example.org"], blocked=["cdn.example.net"], tech=tech, vol=40, muted=False, mons=2, tabs=2)
def seat(n, status="На связи", online=True, alias="", bound=True, **s):
    return dict(seat=n, alias=alias, bound=bound, online=online, synced=True, status=status, rtt=14, needAt=now - 60000, state={**state, **s} if online else None)
seats = [seat(1, alias="Окно, первый ряд"), seat(2), seat(3, need="Нужна помощь", asks=["video.example.net"]),
         seat(4, "Ограничения неполные", issues=["Брандмауэр Windows выключен. Посторонние программы могут обойти сетевой фильтр."]),
         seat(5, control="help"), seat(6, "Нет входа", session="nologin"), seat(7, "Экран заблокирован", session="locked"), seat(8, "Нет связи", online=False)]
stale = [seat(n, "Нужно обновление", client="0.3", session="nologin") for n in range(1, 9)]
rule = lambda i, **k: dict(id=i, kind="site", effect="block", scope="seat", match="domain", target="games.example.org", until=0, seats=[3]) | k
data = dict(now=now, user="t", lesson=dict(id="l", profile="Класс", teacher="t", ends=now + 10**11, strict=False), control=0, seats=seats,
            rules=[rule("a"), rule("b", kind="app", target="calc", until=now + 600000), *(rule(f"g{i}", cat="Игры", scope="lesson", seats=list(range(1, 9))) for i in range(3))],
            cfg=dict(templates=[dict(name="Класс", strict=False, netoff=False, appsonly=False, noclip=False, allow=["blockly.games"], block=[], cats=["Игры"], apps=["steam"])],
              cats=[dict(name=x, sites=["example.org", "*games*"]) for x in ("Игры", "Социальные сети", "Искусственный интеллект", "Калькуляторы")],
              phrases=["Вернись к заданию", "Сохрани свою работу"], order=list(range(1, 9))),
            undo=True, demo=None, version="0.4", kit=True, signed=True, poll=dict(id="p", q="Всё понятно в задании 4?", opts=["Да", "Частично", "Нет"], seats=[1, 2, 3, 5], votes={"1": 1, "2": 3, "3": 1}), jobs=[dict(id="1", seat=1, name="Проект/main.py", done=4, total=10, state="идёт", note=""), dict(id="2", seat=2, name="Задание.docx", done=1, total=1, state="готово", note="")],
            apps=[dict(id="calc", title="Калькулятор"), dict(id="chrome", title="Google Chrome", browser=True), dict(id="steam", title="Steam")])
idle = data | dict(rules=[], poll=None, seats=[seat(1), *(seat(n, "Не подключено", False, bound=False) for n in range(2, 9))])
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
            if "/session" in u: return r.fulfill(json=dict(setup=setup, version="0.4") if setup is not None else dict(user="Преподаватель", admin=True, setup=False))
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
    menu = lambda item: lambda pg: (pg.get_by_role("button", name="Меню").click(), pg.get_by_role("menuitem", name=item).click())
    setting = lambda t: lambda pg: (menu("Настройки")(pg), pg.get_by_role("button", name=t, exact=True).click())
    pick = lambda pg: pg.locator(".scr").nth(1).click()
    def control(pg):  # двойной щелчок только показывает экран, управление — по кнопке; клавиши уходят ученику, Ctrl+C отпускается в любом порядке
        sent = []; pg.on("request", lambda r: sent.append(r.post_data_json) if r.url.endswith(("/cmd", "/input")) else None)
        pg.locator(".scr").nth(4).dblclick(); pg.get_by_role("button", name="Управлять", exact=True).wait_for(); pg.wait_for_timeout(600)
        assert not sent, "просмотр не должен забирать управление: %s" % sent
        assert pg.evaluate("document.querySelector('#stage').clientHeight === innerHeight"), "картинка не на весь экран"
        pg.wait_for_timeout(4200); assert pg.evaluate("document.querySelector('#vbar').getBoundingClientRect().bottom <= 0"), "панель не спряталась"
        pg.mouse.move(600, 300); pg.wait_for_timeout(300); pg.get_by_role("button", name="Управлять", exact=True).click(); pg.get_by_text("Управляете вы").wait_for()
        pg.evaluate("dispatchEvent(new KeyboardEvent('keydown', { key: 'ы', keyCode: 83 }))"); pg.keyboard.down("Control"); pg.keyboard.down("c"); pg.keyboard.up("Control"); pg.keyboard.up("c"); pg.keyboard.press("Escape"); pg.keyboard.press("Space")
        pg.keyboard.down("Alt"); pg.keyboard.down("Shift"); pg.keyboard.up("Shift"); pg.keyboard.up("Alt")  # смена языка: отдельная команда lang, сами Alt/Shift ученику не уходят
        pg.keyboard.down("Shift"); pg.keyboard.press("A"); pg.keyboard.up("Shift")  # Shift+буква: модификатор придержан и отправлен вместе с буквой
        pg.keyboard.press("Alt"); pg.keyboard.down("Control"); pg.mouse.click(700, 400); pg.keyboard.up("Control")  # одиночный Alt и Ctrl+щелчок
        pg.keyboard.down("Shift"); pg.keyboard.down("F2")  # зажатое отпускается при потере окна
        pg.evaluate("dispatchEvent(new Event('blur'))"); pg.mouse.click(700, 400); pg.wait_for_timeout(500)
        ev = [e for q in sent if "ev" in q for e in q["ev"]]; keys = [(e.get("s") or e.get("vk"), e.get("down")) for e in ev if e["k"] in ("key", "char")]
        assert sent[0]["type"] == "control" and sent[0]["args"] == {"mode": "exclusive"} and sent[0]["seats"] == [5], sent[0]
        # Ctrl+C отпускается в любом порядке; Esc и Space проходят; Alt+Shift даёт lang, не клавиши; Shift+a печатает заглавную.
        assert keys == [("ы", None), (17, True), (67, True), (17, False), (67, False), (27, True), (27, False), (32, True), (32, False), (16, True), ("A", None), (16, False), (18, True), (18, False), (17, True), (17, False), (16, True), (113, True), (16, False), (113, False)], keys
        assert any(e["k"] == "lang" for e in ev), "Alt+Shift не дал смену языка"
        order = [(e["k"], e.get("vk")) for e in ev]; i = order.index(("key", 18))
        after = order[i + 2:]; assert after.index(("key", 17)) < after.index(("down", None)), "Ctrl должен уйти раньше щелчка %s" % after
        assert {"down", "up"} <= {e["k"] for e in ev} and pg.evaluate("!!document.fullscreenElement"), "мышь или весь экран"
    def back(pg):
        pg.locator(".scr").nth(4).dblclick(); pg.get_by_role("button", name="Управлять", exact=True).click(); pg.get_by_role("button", name="Вернуть управление").click(); pg.get_by_role("button", name="Управлять вместе").wait_for(); pg.keyboard.press("Escape"); pg.locator("#view").wait_for(state="hidden")
    shot("1366-класс", 1366, 768)
    shot("1366-обновить", 1366, 768, data | dict(seats=stale, poll=None))
    shot("1366-управление", 1366, 768, act=control)
    shot("1366-после-управления", 1366, 768, act=back)
    shot("1366-панель-тёмная", 1366, 768, act=panel, scheme="dark")
    shot("1440-класс", 1440, 900)
    shot("1440-запреты", 1440, 900, act=menu("Общие запреты"))
    shot("1440-один-ноутбук", 1440, 900, idle)
    shot("1366-первый-запуск", 1366, 768, setup=True)
    shot("1366-меню-места", 1366, 768, act=lambda pg: pg.locator(".seat").nth(1).click(button="right", position=dict(x=20, y=60)))
    shot("1366-события", 1366, 768, act=lambda pg: pg.get_by_role("button", name="События").click())
    shot("1366-выключить", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Выключить").click())
    shot("1366-файлы-тёмная", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Файлы").click(), scheme="dark")
    shot("1366-ограничить", 1366, 768, act=lambda pg: (pick(pg), pg.get_by_role("button", name="Ограничить").click()))
    shot("1366-сообщение", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Сообщение").click())
    shot("1366-показ", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Показать экран").click())
    shot("1366-установщик", 1366, 768, act=menu("Установщик для учеников"))
    shot("1366-опрос", 1366, 768, act=lambda pg: (pg.locator("#foot").get_by_role("button", name="Ещё").click(), pg.get_by_role("menuitem", name="Опрос").click(), pg.get_by_label("Вопрос").fill("Всё понятно?")))
    shot("1366-ответы-тёмная", 1366, 768, act=lambda pg: pg.get_by_role("button", name="Ответы").click(), scheme="dark")
    shot("375-класс", 375, 812)
    shot("375-запреты", 375, 812, act=menu("Общие запреты"))
    shot("375-настройки", 375, 812, act=setting("Категории"))
    shot("375-управление", 375, 812, act=lambda pg: pg.locator(".scr").nth(4).dblclick())
    shot("375-вход", 375, 812, setup=False)
    shot("375-панель", 375, 812, act=lambda pg: (panel(pg), pg.locator("#panel").scroll_into_view_if_needed()))
    b.close()
sys.exit(failed)
