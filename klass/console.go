package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"klass/slices"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed ui/index.html
var page []byte

type api struct {
	c     *Coord
	token string
	host  string
	quit  func()
	mu    sync.Mutex
	user  *User // кто вошёл; nil — окно закрыто паролем
}

func (a *api) me() *User { a.mu.Lock(); defer a.mu.Unlock(); return a.user }

func (a *api) login(u *User) {
	a.mu.Lock()
	a.user = u
	a.mu.Unlock()
	if u != nil {
		a.c.mu.Lock()
		a.c.user = u.Name
		a.c.mu.Unlock()
		a.c.log.add(Event{Author: u.Name, Type: "Вход", Result: stApplied})
	}
}

var adminOnly = []string{"bind", "revoke", "users", "userset", "userdel", "import", "kit", "update"}
var beforeLogin = []string{"session", "login", "setup", "quit"}

func runConsole(dir, listen string, open bool) error {
	dpiAware() // иначе показ своего экрана обрежется при масштабе Windows больше 100%
	urlFile := filepath.Join(dir, "console.dat")
	c, err := newCoord(dir, "")
	if err != nil {
		return err
	}
	tl, err := c.listen(listen)
	if err != nil {
		var old string // консоль уже работает: показываем её окно
		if loadSecret(urlFile, &old) == nil && open {
			return openWindow(old)
		}
		return fmt.Errorf("порт %s занят: %w", listen, err)
	}
	defer tl.Close()
	hl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	go c.answerFind(listen)
	a := &api{c: c, token: randHex(24), host: hl.Addr().String(), quit: cancel}
	url := "http://" + a.host + "/#" + a.token
	if err = saveSecret(urlFile, url, false); err != nil {
		return err
	}
	defer os.Remove(urlFile)
	srv := &http.Server{Handler: a.handler(), ReadHeaderTimeout: 5 * time.Second}
	go srv.Serve(hl)
	if open {
		if err = openWindow(url); err != nil {
			log.Println("окно:", err)
		}
	} else {
		fmt.Println(url)
	}
	c.log.clean(time.Now())
	away := 0
	t := time.NewTicker(time.Second)
	for i := 1; ; i++ {
		select {
		case <-ctx.Done():
			time.Sleep(200 * time.Millisecond)
			return srv.Close()
		case <-t.C:
			if away++; !locked() {
				away = 0
			}
			if away > 3 && a.me() != nil { // отошёл и заблокировал Windows: нужен новый вход
				a.login(nil)
				c.stopDemo()
			}
			c.tick(locked())
			if i%3600 == 0 {
				c.log.clean(time.Now())
			}
		}
	}
}

func openWindow(url string) error {
	for _, v := range []string{"ProgramFiles(x86)", "ProgramFiles"} {
		if e := filepath.Join(os.Getenv(v), `Microsoft\Edge\Application\msedge.exe`); fileExists(e) {
			return exec.Command(e, "--app="+url).Start()
		}
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

type SeatView struct {
	Seat   int    `json:"seat"`
	Alias  string `json:"alias"`
	Bound  bool   `json:"bound"`
	Online bool   `json:"online"`
	Synced bool   `json:"synced"` // место подтвердило последнюю версию правил
	Status string `json:"status"`
	State  *State `json:"state"`
	RTT    int    `json:"rtt"`
	NeedAt int64  `json:"needAt"`
	Extra  int    `json:"extra"`
	Name   string `json:"name"`
	Absent bool   `json:"absent"`
}

func (c *Coord) view() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uiSeen = time.Now()
	seats := []SeatView{}
	g := c.st.Cfg.group(c.st.Cfg.Active)
	var demo *Demo
	if c.demo != nil {
		d := *c.demo
		demo = &d
	}
	var poll *Poll
	if c.poll != nil {
		p := *c.poll
		p.Votes = map[int]int{}
		for n, v := range c.poll.Votes {
			p.Votes[n] = v
		}
		poll = &p
	}
	for _, n := range allSeats() {
		v := SeatView{Seat: n, Status: "Не подключено", Extra: c.st.Extra[n], Absent: slices.Contains(c.st.Cfg.Absent, n)}
		if g != nil {
			v.Name = g.Students[n]
		}
		if s := c.st.Seats[n]; s != nil {
			v.Bound, v.Alias, v.Status = true, s.Alias, "Нет связи"
		}
		if k := c.conns[n]; k != nil && k.state.Client != "" && time.Since(k.seen) < 6*time.Second {
			s := k.state
			v.Online, v.State, v.Synced, v.RTT, v.NeedAt = true, &s, s.Ver == c.st.Ver, k.rtt, k.needAt
			switch {
			case s.Client != version:
				v.Status = "Ошибка"
				s.Issues = append(slices.Clone(s.Issues), "Версия клиента "+s.Client+", нужна "+version)
			case s.Session == "nologin":
				v.Status = "Нет входа"
			case s.Session == "locked":
				v.Status = "Экран заблокирован"
			case len(s.Issues) > 0 || len(s.Pending) > 0 || !v.Synced:
				v.Status = "Ограничения неполные"
			default:
				v.Status = "Готово"
			}
		}
		seats = append(seats, v)
	}
	rules := c.st.Rules
	if rules == nil {
		rules = []TRule{}
	}
	return map[string]any{"now": nowMs(), "user": c.user, "lesson": c.st.Lesson, "rules": rules, "seats": seats, "control": c.ctlSeat, "apps": catalog, "jobs": append([]Job{}, c.jobs...), "demo": demo, "poll": poll, "kit": len(studentBin) > 0, "version": version, "undo": c.undo != nil, "cfg": c.st.Cfg}
}

func (a *api) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src blob: data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Write(page)
	})
	post := func(name string, f func(b *json.Decoder) (any, error)) {
		mux.HandleFunc("/api/"+name, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "POST", http.StatusMethodNotAllowed)
				return
			}
			if u := a.me(); slices.Contains(adminOnly, name) && (u == nil || !u.Admin) {
				http.Error(w, `{"error":"нужны права администратора"}`, http.StatusForbidden)
				return
			}
			out, err := f(json.NewDecoder(r.Body))
			w.Header().Set("Content-Type", "application/json")
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				out = map[string]string{"error": err.Error()}
			}
			json.NewEncoder(w).Encode(out)
		})
	}
	c := a.c
	ok := func(err error) (any, error) { return struct{}{}, err }
	post("state", func(*json.Decoder) (any, error) { return c.view(), nil })
	post("session", func(*json.Decoder) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		out := map[string]any{"setup": len(c.st.Users) == 0, "version": version}
		if u := a.me(); u != nil {
			out["user"], out["admin"] = u.Name, u.Admin
		}
		return out, nil
	})
	type cred struct {
		Name  string `json:"name"`
		Pass  string `json:"pass"`
		Admin bool   `json:"admin"`
	}
	var slow sync.Mutex // попытки входа идут по одной
	post("login", func(d *json.Decoder) (any, error) {
		var q cred
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		slow.Lock()
		defer slow.Unlock()
		u := c.checkUser(q.Name, q.Pass)
		if u == nil {
			time.Sleep(time.Second)
			c.log.add(Event{Type: "Вход", Result: stRejected})
			return nil, errors.New("неверное имя или пароль")
		}
		a.login(u)
		return ok(nil)
	})
	post("setup", func(d *json.Decoder) (any, error) {
		var q cred
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		slow.Lock()
		defer slow.Unlock()
		c.mu.Lock()
		n := len(c.st.Users)
		c.mu.Unlock()
		if n > 0 {
			return nil, errors.New("администратор уже создан")
		}
		if err := c.setUser(q.Name, q.Pass, true); err != nil {
			return nil, err
		}
		a.login(c.checkUser(q.Name, q.Pass))
		return ok(nil)
	})
	post("lock", func(*json.Decoder) (any, error) { a.login(nil); c.stopDemo(); return ok(nil) })
	post("users", func(*json.Decoder) (any, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		out := []cred{}
		for _, u := range c.st.Users {
			out = append(out, cred{Name: u.Name, Admin: u.Admin})
		}
		return out, nil
	})
	post("userset", func(d *json.Decoder) (any, error) {
		var q cred
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return ok(c.setUser(q.Name, q.Pass, q.Admin))
	})
	post("userdel", func(d *json.Decoder) (any, error) {
		var n string
		if err := d.Decode(&n); err != nil {
			return nil, err
		}
		if strings.EqualFold(n, a.me().Name) {
			return nil, errors.New("нельзя удалить себя")
		}
		return ok(c.dropUser(n))
	})
	saveCfg := func(d *json.Decoder) (any, error) {
		var q Config
		if err := d.Decode(&q); err != nil {
			return nil, errors.New("неверный файл настроек")
		}
		if err := q.validate(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.st.Cfg = q
		return ok(c.save())
	}
	post("config", saveCfg)
	post("import", saveCfg)
	post("start", func(d *json.Decoder) (any, error) {
		var q struct {
			Template
			Change bool `json:"change"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return ok(c.start(q.Template, q.Change))
	})
	post("undo", func(*json.Decoder) (any, error) { return ok(c.undoLast()) })
	post("break", func(d *json.Decoder) (any, error) {
		var on bool
		if err := d.Decode(&on); err != nil {
			return nil, err
		}
		return ok(c.setBreak(on))
	})
	post("extra", func(d *json.Decoder) (any, error) {
		var q struct{ Seat, Minutes int }
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return ok(c.extra(q.Seat, q.Minutes))
	})
	post("cat", func(d *json.Decoder) (any, error) { // категория целиком для выбранных мест
		var q struct {
			Name    string `json:"name"`
			Seats   []int  `json:"seats"`
			Minutes int    `json:"minutes"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return ok(c.addCat(q.Name, q.Seats, q.Minutes))
	})
	post("demo", func(d *json.Decoder) (any, error) {
		var q Demo
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return ok(c.startDemo(q))
	})
	post("demopause", func(d *json.Decoder) (any, error) {
		var on bool
		if err := d.Decode(&on); err != nil {
			return nil, err
		}
		c.pauseDemo(&on)
		return ok(nil)
	})
	post("sources", func(*json.Decoder) (any, error) { // что можно показать ученикам
		return map[string]any{"wins": demoWindows(), "mons": len(monitors())}, nil
	})
	post("poll", func(d *json.Decoder) (any, error) {
		var q Poll
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return c.startPoll(q)
	})
	post("polloff", func(*json.Decoder) (any, error) { c.stopPoll(); return ok(nil) })
	post("kit", func(*json.Decoder) (any, error) {
		dir, code, err := c.makeKit()
		if err != nil {
			return nil, err
		}
		exec.Command("explorer", dir).Start()
		return map[string]string{"dir": dir, "code": code}, nil
	})
	post("update", func(d *json.Decoder) (any, error) {
		var seats []int
		if err := d.Decode(&seats); err != nil {
			return nil, err
		}
		c.mu.Lock()
		busy := c.st.Lesson != nil
		c.mu.Unlock()
		if busy {
			return nil, errors.New("сначала завершите урок")
		}
		for _, n := range seats {
			go c.updateSeat(n)
		}
		return ok(nil)
	})
	post("demooff", func(*json.Decoder) (any, error) { c.stopDemo(); return ok(nil) })
	post("collect", func(d *json.Decoder) (any, error) {
		var seats []int
		if err := d.Decode(&seats); err != nil {
			return nil, err
		}
		dir, err := c.collectDir()
		if err != nil {
			return nil, err
		}
		for _, n := range seats {
			go c.collect(n, dir)
		}
		return map[string]string{"dir": dir}, nil
	})
	post("openworks", func(*json.Decoder) (any, error) {
		dir, err := c.collectDir()
		if err == nil {
			err = os.MkdirAll(dir, 0o755)
		}
		if err == nil {
			err = exec.Command("explorer", dir).Start()
		}
		return ok(err)
	})
	post("wake", func(d *json.Decoder) (any, error) {
		var n int
		if err := d.Decode(&n); err != nil {
			return nil, err
		}
		c.mu.Lock()
		m := c.st.MACs[n]
		c.mu.Unlock()
		return ok(wake(m))
	})
	mux.HandleFunc("/api/upload", func(w http.ResponseWriter, r *http.Request) { // тело запроса — сам файл
		w.Header().Set("Content-Type", "application/json")
		fail := func(s string) {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": s})
		}
		name := r.URL.Query().Get("name")
		if _, err := safeRel(name); err != nil || r.Method != http.MethodPost {
			fail("недопустимое имя файла")
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, fileMax))
		if err != nil {
			fail("файл больше 100 МБ")
			return
		}
		for _, s := range strings.Split(r.URL.Query().Get("seats"), ",") {
			if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= seatCount {
				go c.sendFile(n, name, b)
			}
		}
		w.Write([]byte("{}"))
	})
	post("end", func(*json.Decoder) (any, error) { return ok(c.end("досрочно")) })
	post("extend", func(d *json.Decoder) (any, error) {
		var m int
		if err := d.Decode(&m); err != nil {
			return nil, err
		}
		return ok(c.extend(m))
	})
	post("rule", func(d *json.Decoder) (any, error) {
		var q struct {
			TRule
			Minutes int `json:"minutes"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		q.Until = 0
		return ok(c.addRule(q.TRule, q.Minutes))
	})
	post("unrule", func(d *json.Decoder) (any, error) {
		var id string
		if err := d.Decode(&id); err != nil {
			return nil, err
		}
		return ok(c.dropRule(id))
	})
	post("cmd", func(d *json.Decoder) (any, error) {
		var q struct {
			Seats []int             `json:"seats"`
			Type  string            `json:"type"`
			Args  map[string]string `json:"args"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		if q.Type == "control" && len(q.Seats) != 1 {
			return nil, errors.New("управление доступно только для одного места")
		}
		return c.sendAll(q.Seats, q.Type, q.Args), nil
	})
	post("input", func(d *json.Decoder) (any, error) {
		var q struct {
			Seat int     `json:"seat"`
			Ev   []Input `json:"ev"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		c.input(q.Seat, q.Ev)
		return ok(nil)
	})
	post("bind", func(d *json.Decoder) (any, error) {
		var q struct {
			Seat  int    `json:"seat"`
			Alias string `json:"alias"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		return c.newCode(q.Seat, clip(q.Alias, 60))
	})
	post("revoke", func(d *json.Decoder) (any, error) {
		var n int
		if err := d.Decode(&n); err != nil {
			return nil, err
		}
		return ok(c.revoke(n))
	})
	post("quit", func(*json.Decoder) (any, error) {
		c.mu.Lock()
		busy := c.st.Lesson != nil
		c.mu.Unlock()
		if busy {
			return nil, errors.New("сначала завершите урок")
		}
		defer a.quit()
		return ok(nil)
	})
	mux.HandleFunc("/api/frame", func(w http.ResponseWriter, r *http.Request) {
		seat, _ := strconv.Atoi(r.FormValue("seat"))
		mon, _ := strconv.Atoi(r.FormValue("mon"))
		width, _ := strconv.Atoi(r.FormValue("w"))
		b, err := c.getFrame(seat, width, mon)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(b)
	})
	mux.HandleFunc("/api/journal", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Write(c.log.csv())
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store") // кадры не должны попасть в кэш на диске
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Host != a.host || (r.URL.Path != "/" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Klass")), []byte(a.token)) != 1) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.URL.Path != "/api/upload" { // тело читаем до ответа: иначе Windows может оборвать соединение раньше него
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err != nil {
				http.Error(w, `{"error":"слишком большой запрос"}`, http.StatusRequestEntityTooLarge)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(b))
		}
		if n := strings.TrimPrefix(r.URL.Path, "/api/"); r.URL.Path != "/" && a.me() == nil && !slices.Contains(beforeLogin, n) {
			http.Error(w, `{"error":"нужен вход"}`, http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
