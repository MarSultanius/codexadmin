package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAgent подтверждает команды, не трогая экран и ввод компьютера.
type fakeAgent struct {
	c    *Client
	sent chan Msg
}

func (f *fakeAgent) send(m Msg) error {
	select {
	case f.sent <- m:
	default:
	}
	if m.T == "cmd" {
		go f.c.fromAgent(Msg{T: "ack", Ack: &Ack{ID: m.Cmd.ID, Status: stApplied}}, nil)
	}
	if m.T == "frame" {
		go f.c.fromAgent(Msg{}, []byte("кадр"))
	}
	return nil
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("не дождались: " + what)
}

type rig struct {
	c    *Coord
	addr string
}

func newRig(t *testing.T) *rig {
	c, err := newCoord(t.TempDir(), "тест")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := c.listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop); ln.Close() })
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
				c.tick(false)
			}
		}
	}()
	return &rig{c, ln.Addr().String()}
}

func (r *rig) enroll(t *testing.T, seat int) ClientCfg {
	code, err := r.c.newCode(seat, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := enroll(r.addr, code, seat)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExtID = devExtID
	return *cfg
}

func startSeat(t *testing.T, dir string, cfg ClientCfg) (*Client, *fakeAgent, func()) {
	c := newClient(dir, cfg)
	a := &fakeAgent{c, make(chan Msg, 1000)}
	c.setAgent(a, "ok")
	c.fromAgent(Msg{Agent: &AgentInfo{Bar: true}}, nil)
	stop := make(chan struct{})
	var once bool
	f := func() {
		if !once {
			once = true
			close(stop)
			time.Sleep(400 * time.Millisecond) // цикл дописал policy.json
		}
	}
	t.Cleanup(f)
	go c.run(stop)
	return c, a, f
}

func (c *Client) blocks(url string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return decide(c.pol.webRules(nowMs()), url) != nil
}

func (r *rig) online(n int) bool {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	k := r.c.conns[n]
	return k != nil && k.state.Client != ""
}

func ban(seats ...int) TRule {
	return TRule{Rule: Rule{Kind: "site", Effect: "block", Match: "domain", Target: "example.org"}, Seats: seats}
}

func TestSeatIsolationAndOffline(t *testing.T) { // T06, T07, T10, T14
	t.Parallel()
	r := newRig(t)
	cfg3, cfg4, cfg8 := r.enroll(t, 3), r.enroll(t, 4), r.enroll(t, 8)
	d3 := t.TempDir()
	c3, _, stop3 := startSeat(t, d3, cfg3)
	c4, _, _ := startSeat(t, t.TempDir(), cfg4)
	eventually(t, "связь", func() bool { return r.online(3) && r.online(4) })
	if err := r.c.begin(Lesson{Profile: "Обычный урок"}, 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.c.addRule(ban(3), 0); err != nil {
		t.Fatal(err)
	}
	const u = "https://www.example.org/"
	eventually(t, "запрет на 03", func() bool { return c3.blocks(u) })
	if c4.blocks(u) {
		t.Fatal("запрет попал на место 04")
	}
	// Перезапуск службы без связи: запрет и срок на месте.
	c3.mu.Lock()
	ends := c3.pol.Lesson.Ends
	c3.mu.Unlock()
	stop3()
	off := cfg3
	off.Server = "127.0.0.1:1"
	c3, _, stop3 = startSeat(t, d3, off)
	if !c3.blocks(u) || c3.pol.Lesson.Ends != ends {
		t.Fatal("после перезапуска правило или срок потеряны")
	}
	// Опоздавшее место получает остаток, а не полный урок.
	c8, a8, _ := startSeat(t, t.TempDir(), cfg8)
	eventually(t, "урок на 08", func() bool { c8.mu.Lock(); defer c8.mu.Unlock(); return c8.pol.Lesson != nil })
	c8.mu.Lock()
	diff := c8.pol.Lesson.Ends - ends
	c8.mu.Unlock()
	if diff > 200 || diff < -200 {
		t.Fatal("срок опоздавшего места отличается на", diff, "мс")
	}
	for len(a8.sent) > 0 {
		if m := <-a8.sent; m.T == "cmd" {
			t.Fatal("воспроизведена разовая команда", m.Cmd.Type)
		}
	}
	// Досрочное завершение: на связи снято, без связи ждёт.
	if err := r.c.end(""); err != nil {
		t.Fatal(err)
	}
	eventually(t, "снятие на 04", func() bool { c4.mu.Lock(); defer c4.mu.Unlock(); return c4.pol.Lesson == nil })
	if !c3.blocks(u) {
		t.Fatal("отключённое место сняло запрет без команды и срока")
	}
	stop3()
	c3, _, _ = startSeat(t, d3, cfg3)
	eventually(t, "снятие на 03 после связи", func() bool { return !c3.blocks(u) })
}

func TestExpiryAndClock(t *testing.T) {
	t.Parallel()
	d := t.TempDir()
	c := newClient(d, ClientCfg{Base: []Rule{{Kind: "site", Effect: "block", Match: "domain", Target: "base.org"}}})
	n := nowMs()
	rule := ban().Rule
	rule.ID, rule.Scope, rule.Until = "x", "seat", n+300
	if err := c.applyPolicy(Policy{Ver: 5, Now: n, Lesson: &Lesson{ID: "l", Ends: n + 900}, Rules: []Rule{rule}}); err != nil {
		t.Fatal(err)
	}
	if !c.blocks("https://example.org/") {
		t.Fatal("нет запрета")
	}
	if c.applyPolicy(Policy{Ver: 4, Now: n}) == nil {
		t.Fatal("принята старая версия")
	}
	bad := rule
	bad.Scope = "base"
	if c.applyPolicy(Policy{Ver: 9, Now: n, Rules: []Rule{bad}}) == nil {
		t.Fatal("принят базовый запрет по сети")
	}
	time.Sleep(350 * time.Millisecond)
	c.mu.Lock()
	c.expire()
	c.mu.Unlock()
	if c.blocks("https://example.org/") || !c.blocks("https://base.org/") {
		t.Fatal("срок запрета или базовый запрет нарушен")
	}
	time.Sleep(600 * time.Millisecond)
	c.mu.Lock()
	c.expire()
	if c.pol.Lesson != nil {
		t.Fatal("урок не закончился сам")
	}
	c.mu.Unlock()
	// Часы перевели назад: ограничение не продлевается, ошибка видна.
	b := `{"Saved":` + "99999999999999" + `,"Policy":{"ver":1,"lesson":{"id":"l","ends":99999999999999},"rules":[]}}`
	os.WriteFile(filepath.Join(d, "policy.json"), []byte(b), 0o600)
	if c = newClient(d, ClientCfg{}); c.pol.Lesson != nil || !c.clockBad {
		t.Fatal("недостоверное время продлило урок")
	}
}

func TestTrust(t *testing.T) { // T13
	t.Parallel()
	r := newRig(t)
	cfg := r.enroll(t, 1)
	if _, err := r.c.newCode(1, ""); err == nil {
		t.Fatal("выдан код на занятое место")
	}
	code, _ := r.c.newCode(2, "")
	if _, err := enroll(r.addr, code, 5); err == nil {
		t.Fatal("код сработал для чужого места")
	}
	other := newRig(t)
	if _, err := enroll(other.addr, code, 2); err == nil || !strings.Contains(err.Error(), "отпечаток") {
		t.Fatal("ноутбук доверился чужому координатору:", err)
	}
	if _, err := enroll(r.addr, code, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := enroll(r.addr, code, 2); err == nil {
		t.Fatal("код сработал дважды")
	}
	c, _, _ := startSeat(t, t.TempDir(), cfg)
	eventually(t, "связь", func() bool { return r.online(1) })
	if _, err := r.c.getFrame(1, 320, 0); err == nil {
		t.Fatal("кадр вне урока")
	}
	// Место само отказывает вне урока, даже если координатор попросит.
	if a := c.exec(Cmd{ID: "1", Seat: 1, Type: "control", Issued: 1, Expires: 2}); a.Status != stRejected {
		t.Fatal("управление вне урока", a)
	}
	r.c.begin(Lesson{Profile: "Практика"}, 1, nil)
	eventually(t, "кадр", func() bool { b, _ := r.c.getFrame(1, 320, 0); return string(b) == "кадр" })
	id := r.c.st.Lesson.ID
	cmd := Cmd{ID: "2", Lesson: id, Seat: 1, Type: "message", Args: map[string]string{"text": "a"}, Issued: 1, Expires: 2}
	if a := c.exec(cmd); a.Status != stApplied {
		t.Fatal(a)
	}
	if a := c.exec(cmd); a.Status != stRejected {
		t.Fatal("повтор принят")
	}
	cmd.ID, cmd.Seat = "3", 2
	if a := c.exec(cmd); a.Status != stRejected {
		t.Fatal("чужое место")
	}
	r.c.end("")
	if err := r.c.revoke(1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	if r.online(1) {
		t.Fatal("отозванное устройство на связи")
	}
	if !strings.Contains(string(r.c.log.csv()), "устройство отозвано") {
		t.Fatal("отказа нет в журнале")
	}
}

func TestControlReleasedWithoutUI(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	_, a, _ := startSeat(t, t.TempDir(), r.enroll(t, 1))
	eventually(t, "связь", func() bool { return r.online(1) })
	r.c.begin(Lesson{Profile: "Практика"}, 1, nil)
	time.Sleep(200 * time.Millisecond)
	r.c.view()
	if x := r.c.command(1, "control", map[string]string{"mode": "exclusive"}); x.Status != stApplied {
		t.Fatal(x)
	}
	eventually(t, "возврат ввода без окна консоли", func() bool {
		for len(a.sent) > 0 {
			if m := <-a.sent; m.T == "cmd" && m.Cmd.Type == "control" && m.Cmd.Args["mode"] == "" {
				return true
			}
		}
		return false
	})
}

func TestJournalRetention(t *testing.T) {
	t.Parallel()
	j := &Journal{dir: t.TempDir()}
	old := filepath.Join(j.dir, "2020-01-01.jsonl")
	os.WriteFile(old, []byte("{}\n"), 0o600)
	j.add(Event{Type: "=1+1", Result: stApplied})
	j.clean(time.Now())
	if fileExists(old) || !strings.Contains(string(j.csv()), "'=1+1") {
		t.Fatal("старый журнал не удалён или формула не обезврежена")
	}
}

func TestLocalEndpointsClosed(t *testing.T) {
	t.Parallel()
	c := newClient(t.TempDir(), ClientCfg{ExtID: devExtID})
	for _, origin := range []string{"", "https://example.org", "chrome-extension://other"} {
		q := httptest.NewRequest("POST", "http://"+extAddr+"/ask", strings.NewReader(`"a.org"`))
		q.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		if c.extHandler().ServeHTTP(w, q); w.Code != http.StatusForbidden {
			t.Error("мост открыт для", origin)
		}
	}
	a := &api{token: "секрет", host: "127.0.0.1:1"}
	w := httptest.NewRecorder()
	if a.handler().ServeHTTP(w, httptest.NewRequest("POST", "http://127.0.0.1:1/api/end", nil)); w.Code != http.StatusForbidden {
		t.Error("консоль открыта без ключа")
	}
}
