"""Настоящие консоль, служба места и расширение в отдельном браузере Playwright.
Запуск: python tools/check_live.py [quiet] [calc]. На экране на минуту появится полоска ученика; quiet не трогает звук и не открывает окна опроса и показа, calc откроет калькулятор."""
import ctypes, http.server, json, socket, os, pathlib, shutil, subprocess as sp, sys, tempfile, threading, time, urllib.error, urllib.request as rq
from playwright.sync_api import sync_playwright

root = pathlib.Path(__file__).parent.parent; exe = str(root / "dist/klass.exe")
d = tempfile.mkdtemp(); ps = []; fails = 0
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(s):
        s.send_response(200); s.send_header("Content-Type", "text/html; charset=utf-8"); s.end_headers()
        s.wfile.write(f"<title>{s.headers['Host']}</title><h1>открыто</h1>".encode())
    def log_message(s, *a): pass
srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H); threading.Thread(target=srv.serve_forever, daemon=True).start()
def ok(name, v):
    global fails; fails += not v; print("ok  " if v else "FAIL", name, flush=True)
pump = lambda: time.sleep(.1)
def until(f, s=8):
    e = time.time() + s
    while time.time() < e:
        try:
            if r := f(): return r
        except Exception: pass
        pump()  # time.sleep не пропускает события браузера, и url страниц устаревает
U = ctypes.windll.user32
def window(title):  # видимое окно с таким заголовком
    h = U.FindWindowW(None, title); return h if h and U.IsWindowVisible(h) else 0
def click(h, x, y, up_only=True):
    for m in ([0x202] if up_only else [0x201, 0x200, 0x202]): U.PostMessageW(h, m, 0, y << 16 | x)
def calcs(): return "CalculatorApp" in sp.run(["tasklist", "/fi", "imagename eq CalculatorApp.exe"], capture_output=True).stdout.decode("cp866", "ignore")
try:
    p = sp.Popen([exe, "console", "-nobrowser", "-listen", "127.0.0.1:47999", "-data", d + "/t"], stdout=sp.PIPE, env=dict(os.environ, KLASS_TEST_DESKTOP=d + "/docs")); ps.append(p)
    base, key = p.stdout.readline().decode().strip().split("/#")
    def api(n, v=None):
        try: return json.load(rq.urlopen(rq.Request(base + "/api/" + n, json.dumps(v).encode(), {"X-Klass": key}), timeout=15))
        except urllib.error.HTTPError as e: raise RuntimeError(e.read().decode())
    def refused(n, v=None):
        try: api(n, v)
        except RuntimeError: return True
    ok("до входа окно закрыто", refused("state") and refused("config", {}) and refused("rules", {}))
    api("setup", dict(name="Проверка", **{"pass": "test-" + key[:8]}))
    ok("второй администратор без входа не создаётся", refused("setup", dict(name="Чужой", **{"pass": "123456"})))
    api("lock"); ok("неверный пароль не подходит", refused("login", dict(name="Проверка", **{"pass": "другой пароль"})) and refused("state"))
    api("login", dict(name="Проверка", **{"pass": "test-" + key[:8]}))
    seat = lambda: api("state")["seats"][0]
    def rule(**k): api("rule", dict(seats=[1], kind="site", effect="block", match="domain", minutes=5, reason="Проверка") | k); return api("state")["rules"][-1]["id"]
    cmd = lambda t, **a: api("cmd", dict(seats=[1], type=t, args=a))["1"]
    sp.run([exe, "dev-enroll", "-server", "127.0.0.1:47999", "-seat", "1", "-code", api("bind", dict(seat=1, alias="")), "-data", d + "/s"], check=True)
    env = dict(os.environ, KLASS_TEST_DESKTOP=d + "/desk")
    ps.append(sp.Popen([exe, "dev-client", "-data", d + "/s", "-testhosts", f"127.0.0.1:{srv.server_port}"], stderr=open(d + "/client.log", "wb"), env=env))
    def rules(**k): api("rules", k); until(lambda: seat()["synced"])
    ok("класс открыт сразу, без урока", until(lambda: seat()["status"] != "Не подключено" and api("state")["lesson"]))
    ok("игры закрыты с первого запуска", any(r["target"] == "chess" for r in api("state")["rules"]))
    with sync_playwright() as pw:
        c = pw.chromium.launch_persistent_context(d + "/b", channel="msedge", headless=True, ignore_default_args=["--disable-extensions"], args=[
            f"--disable-extensions-except={root/'ext'}", f"--load-extension={root/'ext'}", f"--host-resolver-rules=MAP *.test 127.0.0.1:{srv.server_port}"])
        idle = c.pages[0]; pump = lambda: idle.wait_for_timeout(100)
        ok("расширение на связи", until(lambda: seat()["online"] and seat()["state"]["tabs"] >= 0, 40))
        blocked = lambda pg: "blocked.html" in pg.url
        def go(pg, u):
            try: pg.goto(u, timeout=5000)
            except Exception: pass
            return pg
        a, b = go(c.new_page(), "http://www.bad.test/x?secret=1"), go(c.new_page(), "http://good.test/")
        ok("неигровой сайт открыт", not blocked(a))
        rules()
        t = cmd("listTabs")["data"]
        ok("список вкладок без адресов и параметров", len([x for x in t if x["host"].endswith(".test")]) == 2 and "secret" not in json.dumps(t))
        gid = next(x["id"] for x in t if x["host"] == "good.test")
        ok("T05 закрыта одна вкладка", cmd("closeTab", tab=str(gid))["status"] == "Применено" and until(b.is_closed) and not a.is_closed())
        b = go(c.new_page(), "http://good.test/"); ok("T05 адрес открывается снова", not blocked(b))
        t0 = time.time(); r1 = rule(target="bad.test")
        ok("T06 открытая вкладка закрыта правилом", until(lambda: blocked(a))); print(f"     за {time.time()-t0:.1f} с")
        ok("место подтвердило правило", until(lambda: not seat()["state"]["pending"]))
        ok("T06 повторное открытие и поддомен", blocked(go(c.new_page(), "http://bad.test/")) and blocked(go(c.new_page(), "http://a.b.bad.test/")))
        ok("похожий домен открыт", not blocked(go(b, "http://notbad.test/")))
        a.bring_to_front(); a.wait_for_timeout(300)
        ok("страница отказа называет сайт и причину", "www.bad.test" in a.inner_text("main") and "Проверка" in a.inner_text("main"))
        a.click("#ask"); ok("просьба дошла до учителя", until(lambda: "www.bad.test" in (seat()["state"]["asks"] or [])))
        api("rule", dict(seats=[1], kind="site", effect="except", target=r1, minutes=5))
        ok("исключение открывает сайт", until(lambda: a.inner_text("#ask") == "Открыть сайт"))
        a.click("#ask"); a.wait_for_url("http://www.bad.test/**", timeout=4000); ok("возврат на сайт", True)
        rule(match="path", target="good.test/games"); until(lambda: not seat()["state"]["pending"])
        go(b, "http://good.test/"); b.evaluate("history.pushState({}, '', '/games/1')")
        ok("переход внутри страницы без перезагрузки", until(lambda: blocked(b)))
        ok("ссылка открыта учителем", cmd("openURL", url="https://good.test/")["status"] == "Применено")
        for r in api("state")["rules"]: api("unrule", r["id"])
        ok("после отмены правил всё открыто", until(lambda: not blocked(go(b, "http://bad.test/"))))
        rules(strict=True, allow=["good.test"])
        ok("строгий режим закрыл чужую вкладку", until(lambda: blocked(b)))
        ok("строгий режим: задание открыто, чужое нет", not blocked(go(c.new_page(), "http://good.test/")) and blocked(go(c.new_page(), "http://any.test/")))
        # Браузер без расширения: Chrome через сетевой фильтр, как у ученика.
        ch = pw.chromium.launch(channel="chrome" if any(os.path.exists(os.environ.get(v, "") + r"\Google\Chrome\Application\chrome.exe") for v in ("ProgramFiles", "ProgramFiles(x86)")) else "msedge", headless=True, args=["--proxy-pac-url=http://127.0.0.1:47903/klass.pac"]); cp = ch.new_page()
        shut = lambda u: "закрыт" in (go(cp, u).title() or "")
        ok("Chrome без расширения: строгий режим", not shut("http://good.test/") and shut("http://any.test/"))
        ok("закрытый узел виден учителю", until(lambda: "any.test" in seat()["state"]["blocked"]))
        def tunnel(h):
            s = socket.create_connection(("127.0.0.1", 47903), 5); s.settimeout(5); s.sendall(f"CONNECT {h}:443 HTTP/1.1\r\nHost: {h}:443\r\n\r\n".encode()); return s, s.recv(100).split()[1]
        s1, code = tunnel("good.test"); s2, no = tunnel("any.test"); ok("HTTPS: разрешённый узел соединяется, чужой нет", code == b"200" and no == b"403")
        ok("фильтр не пускает к местным службам", tunnel("127.0.0.1")[1] == b"403")
        rule(target="good.test"); s1.settimeout(6)
        try: cut = s1.recv(1) == b""
        except ConnectionError: cut = True
        except TimeoutError: cut = False
        ok("запрет рвёт уже открытое соединение", cut)
        ok("Chrome: запрет действует", until(lambda: shut("http://good.test/")))
        ok("событие у учителя", until(lambda: any(e["key"] == "good.test" for e in seat()["state"]["events"])))
        api("undo"); ok("отмена возвращает доступ", until(lambda: not shut("http://good.test/")))
        rules(netoff=True); ok("интернет закрыт полностью", until(lambda: shut("http://good.test/")))
        # Программы: только разрешённые; проверка касается лишь klasstest*.
        t1, t2 = d + "/klasstest1.exe", d + "/klasstest2.exe"; [shutil.copy(root / "dist/testwin.exe", t) for t in (t1, t2)]
        q1, q2 = sp.Popen([t1]), sp.Popen([t2]); ps[:0] = [q1, q2]
        ok("список программ ученика", until(lambda: "exe:klasstest1.exe" in [a["key"] for a in cmd("listApps")["data"]]))
        rules(appsonly=True, apps=["exe:klasstest1.exe"])
        ok("открыта только разрешённая программа", until(lambda: q2.poll() is not None, 12) and q1.poll() is None)
        q3 = sp.Popen([t2]); ps[:0] = [q3]; ok("повторный запуск остановлен", until(lambda: q3.poll() is not None, 5) and q1.poll() is None)
        # Файлы: раздача, сбор, версии.
        rules(); body = os.urandom(700_000)
        def give(): rq.urlopen(rq.Request(base + "/api/upload?name=task.bin&seats=1", body, {"X-Klass": key}), timeout=15)
        give(); got = pathlib.Path(d + "/desk/Класс/Задания/task.bin"); ok("файл роздан без искажений", until(lambda: got.read_bytes() == body))
        out = pathlib.Path(d + "/desk/Класс/Сдать/проект"); out.mkdir(parents=True, exist_ok=True); (out / "main.py").write_text("print(1)", "utf8")
        api("collect", [1]); find = lambda: list(pathlib.Path(d + "/docs").rglob("main*.py")); ok("работа собрана", until(lambda: find() and find()[0].read_text("utf8") == "print(1)"))
        (out / "main.py").write_text("print(2)", "utf8"); api("collect", [1]); ok("вторая версия не затирает первую", until(lambda: len(find()) == 2)); print("     ", find()[0].relative_to(d + "/docs"))
        v = seat()["state"]["vol"]
        if v >= 0 and "quiet" not in sys.argv:
            m = seat()["state"]["muted"]; cmd("volume", level="25"); a1 = until(lambda: seat()["state"]["vol"] == 25); cmd("volume", level="restore")
            ok("звук меняется и возвращается", a1 and until(lambda: (seat()["state"]["vol"], seat()["state"]["muted"]) == (v, m)))
        ok("в проверке питание не меняется", cmd("power", op="shutdown")["status"] == "Отклонено")
        # Опрос: окно у ученика, ответ щелчком, результат у преподавателя.
        if "quiet" not in sys.argv:
            r = api("poll", dict(q="Всё понятно?", opts=["Да", "Нет"], seats=[1])); w = until(lambda: window("Вопрос преподавателя"))
            ok("вопрос на экране ученика", r["1"]["status"] == "Применено" and w)
            k = U.GetDpiForSystem() / 96; click(w, int(200 * k), int((130 + 58 + 10) * k))
            ok("ответ дошёл, окно закрылось", until(lambda: api("state")["poll"]["votes"] == {"1": 2}) and until(lambda: not window("Вопрос преподавателя"))); api("polloff")
        # Предел вкладок: лишняя закрывается, прежние остаются.
        rules(maxtabs=len(c.pages) + 1); until(lambda: not seat()["state"]["pending"])
        x1 = c.new_page(); idle.wait_for_timeout(700)
        try: x2 = c.new_page().is_closed
        except Exception: x2 = lambda: True  # расширение закрыло вкладку раньше, чем её увидел Playwright
        ok("лишняя вкладка закрыта, прежние целы", until(x2) and not x1.is_closed()); rules()
        # Показ: весь экран со звуком и рисунком, потом одно окно.
        if "quiet" not in sys.argv:
            src = api("sources"); mine = next((w["id"] for w in src["wins"] if "klasstest" in w["title"].lower()), 0)
            api("demo", dict(src=0, seats=[1], full=False, sound=True)); view = until(lambda: window("Экран преподавателя")); bar = until(lambda: window("Класс: инструменты показа"))
            ok("показ идёт, панель открыта", api("state")["demo"] and view and bar)
            btn = lambda i: click(bar, int((22 + 84 * i + 40) * k), 10)
            btn(2); g = until(lambda: window("Класс: рисование")); click(g, 300, 500, False); time.sleep(.4); btn(0)
            ok("после рисования мышь возвращается", until(lambda: not window("Класс: рисование")) and window("Класс: рисунок"))
            import winsound; winsound.PlaySound("SystemAsterisk", winsound.SND_ALIAS | winsound.SND_ASYNC); time.sleep(1.2)
            ok("звук показа передаётся без ошибок", api("state")["demo"]["sound"])
            btn(9); ok("пауза с панели", until(lambda: api("state")["demo"]["pause"])); btn(9)
            btn(10); ok("«Закончить» убирает показ и панель", until(lambda: not api("state")["demo"]) and until(lambda: not window("Экран преподавателя") and not window("Класс: инструменты показа") and not window("Класс: рисунок")))
            if mine: api("demo", dict(src=0, seats=[1], full=False, win=mine)); ok("показ одного окна", until(lambda: window("Экран преподавателя"))); api("demooff")
            else: print("SKIP показ одного окна: у проверочной программы нет заголовка")
        f = rq.urlopen(rq.Request(base + "/api/frame?seat=1&w=640", headers={"X-Klass": key}), timeout=5).read(); ok("кадр экрана", f[:2] == b"\xff\xd8")
        rules(strict=True, allow=["good.test"]); ch.close()
        if "calc" in sys.argv:
            if calcs(): print("SKIP калькулятор уже открыт пользователем")
            else:
                os.startfile("calculator:"); ok("калькулятор открыт", until(calcs)); time.sleep(1.5)
                rule(kind="app", match="", target="calc"); ok("T08 открытый калькулятор закрыт", until(lambda: not calcs(), 12))
                try: os.startfile("calculator:")
                except OSError: pass  # Windows сообщает, что запуск прерван
                time.sleep(3); ok("T08 повторный запуск остановлен", not calcs())
        ps.pop().kill(); w = c.new_page()
        ok("без службы правило держится", blocked(go(w, "http://any.test/")))
        c.close()
except BaseException:
    print(open(d + "/client.log", encoding="utf8", errors="replace").read()[-1500:] if os.path.exists(d + "/client.log") else ""); raise
finally:
    for p in ps[::-1]: p.kill()
    time.sleep(.6); shutil.rmtree(d, ignore_errors=True)
sys.exit(fails > 0)
