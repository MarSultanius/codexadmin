"""Настоящие консоль, служба места и расширение в отдельном браузере Playwright.
Запуск: python tools/check_live.py [calc]. На экране на несколько секунд появится индикатор урока; calc откроет калькулятор."""
import http.server, json, os, pathlib, shutil, subprocess as sp, sys, tempfile, threading, time, urllib.error, urllib.request as rq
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
def calcs(): return "CalculatorApp" in sp.run(["tasklist", "/fi", "imagename eq CalculatorApp.exe"], capture_output=True).stdout.decode("cp866", "ignore")
try:
    p = sp.Popen([exe, "console", "-nobrowser", "-listen", "127.0.0.1:47999", "-data", d + "/t"], stdout=sp.PIPE); ps.append(p)
    base, key = p.stdout.readline().decode().strip().split("/#")
    def api(n, v=None):
        try: return json.load(rq.urlopen(rq.Request(base + "/api/" + n, json.dumps(v).encode(), {"X-Klass": key}), timeout=15))
        except urllib.error.HTTPError as e: raise RuntimeError(e.read().decode())
    seat = lambda: api("state")["seats"][0]
    def rule(**k): api("rule", dict(seats=[1], kind="site", effect="block", match="domain", minutes=5, reason="Проверка") | k); return api("state")["rules"][-1]["id"]
    cmd = lambda t, **a: api("cmd", dict(seats=[1], type=t, args=a))["1"]
    sp.run([exe, "dev-enroll", "-server", "127.0.0.1:47999", "-seat", "1", "-code", api("bind", dict(seat=1, alias="")), "-data", d + "/s"], check=True)
    ps.append(sp.Popen([exe, "dev-client", "-data", d + "/s"], stderr=sp.DEVNULL))
    with sync_playwright() as pw:
        c = pw.chromium.launch_persistent_context(d + "/b", channel="msedge", headless=True, ignore_default_args=["--disable-extensions"], args=[
            f"--disable-extensions-except={root/'ext'}", f"--load-extension={root/'ext'}", f"--host-resolver-rules=MAP *.test 127.0.0.1:{srv.server_port}"])
        idle = c.pages[0]; pump = lambda: idle.wait_for_timeout(100)
        ok("расширение на связи", until(lambda: seat()["online"] and not any("Edge" in i for i in seat()["state"]["issues"]), 12))
        blocked = lambda pg: "blocked.html" in pg.url
        def go(pg, u):
            try: pg.goto(u, timeout=5000)
            except Exception: pass
            return pg
        a, b = go(c.new_page(), "http://www.bad.test/x?secret=1"), go(c.new_page(), "http://good.test/")
        ok("до урока сайт открыт", not blocked(a))
        api("start", dict(profile="Обычный урок", minutes=5, rules=[])); until(lambda: seat()["synced"])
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
        api("end"); until(lambda: seat()["synced"])
        ok("после урока всё открыто", until(lambda: not blocked(go(b, "http://bad.test/"))))
        api("start", dict(profile="Практика", strict=True, minutes=5, rules=[dict(seats=list(range(1, 9)), kind="site", effect="allow", match="domain", target="good.test")]))
        ok("строгий режим закрыл чужую вкладку", until(lambda: blocked(b)))
        ok("строгий режим: задание открыто, чужое нет", not blocked(go(c.new_page(), "http://good.test/")) and blocked(go(c.new_page(), "http://any.test/")))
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
finally:
    for p in ps[::-1]: p.kill()
    time.sleep(.6); shutil.rmtree(d, ignore_errors=True)
sys.exit(fails > 0)
