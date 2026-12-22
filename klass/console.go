package main

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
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
}

func runConsole(dir, listen string, open bool) error {
	urlFile := filepath.Join(dir, "console.dat")
	name := "преподаватель"
	if u, e := user.Current(); e == nil {
		name = u.Username
	}
	c, err := newCoord(dir, name)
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
	a := &api{c, randHex(24), hl.Addr().String(), cancel}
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
	t := time.NewTicker(time.Second)
	for i := 1; ; i++ {
		select {
		case <-ctx.Done():
			time.Sleep(200 * time.Millisecond)
			return srv.Close()
		case <-t.C:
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
}

func (c *Coord) view() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.uiSeen = time.Now()
	seats := []SeatView{}
	for _, n := range allSeats() {
		v := SeatView{Seat: n, Status: "Не подключено"}
		if s := c.st.Seats[n]; s != nil {
			v.Bound, v.Alias, v.Status = true, s.Alias, "Нет связи"
		}
		if k := c.conns[n]; k != nil && k.state.Client != "" && time.Since(k.seen) < 6*time.Second {
			s := k.state
			v.Online, v.State, v.Synced = true, &s, s.Ver == c.st.Ver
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
	return map[string]any{"now": nowMs(), "user": c.user, "lesson": c.st.Lesson, "rules": rules, "seats": seats, "control": c.ctlSeat, "apps": catalog}
}

func (a *api) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src blob: data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Write(page)
	})
	post := func(name string, f func(b *json.Decoder) (any, error)) {
		mux.HandleFunc("POST /api/"+name, func(w http.ResponseWriter, r *http.Request) {
			out, err := f(json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)))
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
	post("start", func(d *json.Decoder) (any, error) {
		var q struct {
			Profile string  `json:"profile"`
			Strict  bool    `json:"strict"`
			Minutes int     `json:"minutes"`
			Rules   []TRule `json:"rules"`
		}
		if err := d.Decode(&q); err != nil {
			return nil, err
		}
		if !slices.Contains([]string{"Обычный урок", "Практика", "Контрольная", "Объяснение"}, q.Profile) {
			return nil, errors.New("неизвестный профиль")
		}
		return ok(c.start(Lesson{Profile: q.Profile, Strict: q.Strict}, q.Minutes, q.Rules))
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
		out := map[int]Ack{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for _, n := range q.Seats { // ошибка одного места не прерывает остальные
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := c.command(n, q.Type, q.Args)
				mu.Lock()
				out[n] = r
				mu.Unlock()
			}()
		}
		wg.Wait()
		return out, nil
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
	mux.HandleFunc("GET /api/frame", func(w http.ResponseWriter, r *http.Request) {
		seat, _ := strconv.Atoi(r.FormValue("seat"))
		width, _ := strconv.Atoi(r.FormValue("w"))
		b, err := c.getFrame(seat, width)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(b)
	})
	mux.HandleFunc("GET /api/journal", func(w http.ResponseWriter, r *http.Request) {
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
		mux.ServeHTTP(w, r)
	})
}
