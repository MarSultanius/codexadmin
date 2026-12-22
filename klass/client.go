package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"
)

const version = "0.1-pilot"

type ClientCfg struct {
	Server        string // имя или адрес ноутбука преподавателя с портом
	Seat          int
	CA, Cert, Key []byte
	Student       string // учебная учётная запись; в других сеансах агент не запускается
	ExtID         string
	Base          []Rule // базовые запреты организации, меняет администратор
	BlockBrowsers bool   // при правилах сайтов закрывать браузеры без расширения
}

// Agent — процесс в сеансе ученика: экран, ввод, индикатор.
type Agent interface{ send(Msg) error }

type savedPolicy struct {
	Saved  int64
	Policy Policy
}

type Client struct {
	mu       sync.Mutex
	dir      string
	cfg      ClientCfg
	pol      Policy
	mono     map[string]time.Time // сроки по монотонным часам: перевод часов их не сдвинет
	since    map[string]time.Time // когда запрет программы вступил в силу
	seen     map[string]int64     // выполненные команды → срок хранения
	online   bool
	clockBad bool
	srv      *link
	agent    Agent
	ainfo    AgentInfo
	session  string // ok | nologin
	viewed   time.Time
	acks     map[string]chan Ack
	asks     []string
	ext      extState
	apps     *appWatch
	kick     chan struct{}
}

func newClient(dir string, cfg ClientCfg) *Client {
	c := &Client{dir: dir, cfg: cfg, session: "nologin", since: map[string]time.Time{}, seen: map[string]int64{},
		acks: map[string]chan Ack{}, apps: newAppWatch(), kick: make(chan struct{}, 1)}
	c.ext.wake = make(chan struct{})
	var s savedPolicy
	if b, err := os.ReadFile(c.polPath()); err == nil && json.Unmarshal(b, &s) == nil {
		if nowMs() < s.Saved-120000 { // часы ушли назад: срок недостоверен, запрет не продлеваем
			c.clockBad = true
		} else {
			c.pol = s.Policy
		}
	}
	c.pol.Rules = c.withBase(c.pol.Rules)
	c.arm()
	return c
}

func (c *Client) polPath() string { return filepath.Join(c.dir, "policy.json") }

func (c *Client) withBase(rs []Rule) []Rule {
	out := slices.DeleteFunc(slices.Clone(rs), func(r Rule) bool { return r.Scope == "base" })
	for i, b := range c.cfg.Base {
		b.ID, b.Scope, b.Until = "base"+strconv.Itoa(i+1), "base", 0
		out = append(out, b)
	}
	return out
}

func (c *Client) arm() {
	now, ms := time.Now(), nowMs()
	c.mono = map[string]time.Time{}
	if c.pol.Lesson != nil {
		c.mono["lesson"] = now.Add(time.Duration(c.pol.Lesson.Ends-ms) * time.Millisecond)
	}
	for _, r := range c.pol.Rules {
		if r.Until != 0 {
			c.mono[r.ID] = now.Add(time.Duration(r.Until-ms) * time.Millisecond)
		}
	}
}

// expire убирает истёкшее, если срок вышел хотя бы по одним часам. Под c.mu.
func (c *Client) expire() {
	now, ms := time.Now(), nowMs()
	over := func(id string, until int64) bool {
		m, ok := c.mono[id]
		return ms >= until || (ok && !now.Before(m))
	}
	n := len(c.pol.Rules)
	if l := c.pol.Lesson; l != nil && over("lesson", l.Ends) {
		c.pol.Lesson = nil
		c.pol.Rules = c.withBase(nil)
		n = -1
	}
	c.pol.Rules = slices.DeleteFunc(c.pol.Rules, func(r Rule) bool { return r.Until != 0 && over(r.ID, r.Until) })
	if len(c.pol.Rules) != n {
		c.changed()
	}
}

// changed: сохранить снимок и разбудить исполнителей. Под c.mu.
func (c *Client) changed() {
	b, _ := json.Marshal(savedPolicy{nowMs(), c.pol})
	if err := writeFile(c.polPath(), b); err != nil {
		log.Println("правила не сохранены:", err)
	}
	c.ext.poke()
	c.tellAgent()
}

func (c *Client) tellAgent() {
	if c.agent == nil {
		return
	}
	u := &AgentUI{Viewing: c.online && time.Since(c.viewed) < 5*time.Second}
	if l := c.pol.Lesson; l != nil {
		u.Lesson, u.Profile, u.Ends = true, l.Profile, l.Ends
	}
	go c.agent.send(Msg{T: "ui", UI: u})
}

func (c *Client) applyPolicy(p Policy) error {
	for _, r := range p.Rules {
		if r.Scope == "base" {
			return errors.New("базовые правила по сети не принимаются")
		}
		if err := validateRule(r); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if p.Ver < c.pol.Ver {
		return errors.New("устаревшая версия правил")
	}
	p = p.localize(nowMs())
	p.Rules = c.withBase(p.Rules)
	c.pol, c.clockBad = p, false
	c.arm()
	c.changed()
	return nil
}

// ---- связь с координатором ----

func (c *Client) run(stop <-chan struct{}) {
	go func() {
		t := time.NewTicker(300 * time.Millisecond)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			c.mu.Lock()
			c.expire()
			if i%3 == 0 {
				c.tellAgent()
			}
			c.mu.Unlock()
			c.watchApps()
		}
	}()
	for {
		if err := c.session1(stop); err != nil {
			log.Println("связь:", err)
		}
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) tlsConfig() (*tls.Config, error) {
	key, err := x509.ParseECPrivateKey(c.cfg.Key)
	if err != nil {
		return nil, err
	}
	ca, err := x509.ParseCertificate(c.cfg.CA)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, ServerName: serverName,
		Certificates: []tls.Certificate{{Certificate: [][]byte{c.cfg.Cert}, PrivateKey: key}}}, nil
}

func (c *Client) session1(stop <-chan struct{}) error {
	cfg, err := c.tlsConfig()
	if err != nil {
		return err
	}
	t, err := tls.Dial("tcp", c.cfg.Server, cfg)
	if err != nil {
		return err
	}
	defer t.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-stop:
			t.Close()
		case <-done:
		}
	}()
	l := &link{r: t, w: t}
	c.mu.Lock()
	c.srv, c.online = l, true
	c.mu.Unlock()
	defer func() { // просмотр и ввод заканчиваются сразу, запреты действуют до срока
		c.mu.Lock()
		c.srv, c.online = nil, false
		a := c.agent
		c.tellAgent()
		c.mu.Unlock()
		if a != nil {
			a.send(Msg{T: "release"})
		}
	}()
	for {
		t.SetDeadline(time.Now().Add(4 * time.Second)) // пульс каждую секунду
		m, _, err := l.recv()
		if err != nil {
			return err
		}
		c.fromCoord(l, m)
	}
}

func (c *Client) fromCoord(l *link, m Msg) {
	c.mu.Lock()
	a := c.agent
	lesson := c.pol.Lesson != nil
	c.mu.Unlock()
	switch m.T {
	case "ping":
		if a != nil {
			go a.send(Msg{T: "ping"})
		}
		s := c.state()
		l.send(Msg{T: "state", State: &s})
	case "policy":
		if m.Policy != nil {
			if err := c.applyPolicy(*m.Policy); err != nil {
				log.Println("правила отклонены:", err)
			}
		}
	case "frame":
		if !lesson || a == nil || m.Width < 64 || m.Width > 1920 {
			l.raw('F', nil)
			return
		}
		c.mu.Lock()
		c.viewed = time.Now()
		c.mu.Unlock()
		a.send(m)
	case "input":
		if lesson && a != nil && len(m.Input) <= 200 {
			a.send(m)
		}
	case "cmd":
		if m.Cmd != nil {
			go func() {
				r := c.exec(*m.Cmd)
				r.ID = m.Cmd.ID
				l.send(Msg{T: "ack", Ack: &r})
			}()
		}
	}
}

func (c *Client) exec(cmd Cmd) Ack {
	rej := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	if cmd.Seat != c.cfg.Seat {
		return rej("команда для другого места")
	}
	if !slices.Contains(cmdTypes, cmd.Type) {
		return rej("неизвестная команда")
	}
	// Возраст считаем по часам отправителя: часы учеников могут отставать.
	if cmd.Expires <= cmd.Issued || cmd.Expires-cmd.Issued > 60000 {
		return Ack{Status: stExpired, Reason: "неверный срок команды"}
	}
	c.mu.Lock()
	for id, t := range c.seen {
		if nowMs() > t {
			delete(c.seen, id)
		}
	}
	_, dup := c.seen[cmd.ID]
	c.seen[cmd.ID] = nowMs() + 600000
	l, a := c.pol.Lesson, c.agent
	session := c.session
	c.mu.Unlock()
	switch {
	case dup:
		return rej("повтор команды")
	case l == nil || l.ID != cmd.Lesson:
		return rej("этот урок не идёт")
	}
	arg := cmd.Args
	switch cmd.Type {
	case "handDown":
		c.mu.Lock()
		c.asks = nil
		c.mu.Unlock()
	case "openURL":
		u, err := url.Parse(arg["url"])
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return rej("нужна ссылка https://")
		}
		return c.extCall(cmd.Type, arg)
	case "listTabs", "closeTab":
		return c.extCall(cmd.Type, arg)
	case "closeApp":
		return c.closeApp(arg["app"])
	case "message", "attention":
		if len(arg["text"]) > 1000 {
			return rej("слишком длинный текст")
		}
	case "control":
		if m := arg["mode"]; m != "" && m != "help" && m != "exclusive" {
			return rej("неизвестный режим")
		}
	}
	if a == nil || session != "ok" {
		return rej("ученик не вошёл в учебную учётную запись")
	}
	return c.askAgent(Msg{T: "cmd", Cmd: &cmd}, cmd.ID, 6*time.Second)
}

func (c *Client) askAgent(m Msg, id string, wait time.Duration) Ack {
	ch := make(chan Ack, 1)
	c.mu.Lock()
	a := c.agent
	c.acks[id] = ch
	c.mu.Unlock()
	defer func() { c.mu.Lock(); delete(c.acks, id); c.mu.Unlock() }()
	if a == nil || a.send(m) != nil {
		return Ack{Status: stRejected, Reason: "компонент сеанса не отвечает"}
	}
	select {
	case r := <-ch:
		return r
	case <-time.After(wait):
		return Ack{Status: stExpired, Reason: "компонент сеанса не ответил"}
	}
}

// setAgent вызывает тот, кто запускает агента. nil — агента нет.
func (c *Client) setAgent(a Agent, session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agent, c.session, c.ainfo = a, session, AgentInfo{}
	c.tellAgent()
}

func (c *Client) fromAgent(m Msg, jpg []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if jpg != nil {
		if s := c.srv; s != nil && c.pol.Lesson != nil {
			go s.raw('F', jpg)
		}
		return
	}
	if m.Agent != nil {
		c.ainfo = *m.Agent
	}
	if m.Ack != nil {
		if ch := c.acks[m.Ack.ID]; ch != nil {
			ch <- *m.Ack
			delete(c.acks, m.Ack.ID)
		}
	}
}

func (c *Client) state() State {
	procs := c.apps.running()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := State{Client: version, Ver: c.pol.Ver, Session: c.session, Issues: []string{}, Pending: []string{}, App: c.ainfo.App,
		Domain: c.ext.host, Control: c.ainfo.Control, Left: c.ainfo.Left, Hand: c.ainfo.Hand, Asks: slices.Clone(c.asks)}
	if c.session == "ok" && c.ainfo.Locked {
		s.Session = "locked"
	}
	if c.clockBad {
		s.Issues = append(s.Issues, "Часы ноутбука были переведены назад. Проверьте дату и время.")
	}
	if c.session == "ok" {
		if c.agent == nil || (!c.ainfo.Bar && !c.ainfo.Locked) {
			s.Issues = append(s.Issues, "Индикатор урока не виден ученику. Перезапускается.")
		}
		s.Issues = append(s.Issues, c.ext.issues(procs)...)
		if !c.cfg.BlockBrowsers {
			for _, a := range catalog {
				if a.Browser && procs[a.ID] {
					s.Issues = append(s.Issues, a.Title+": браузер без правил. Закройте его.")
				}
			}
		}
	}
	if c.hasSiteRules() {
		if h := c.ext.want(c.pol.webRules(nowMs())); c.ext.ver != h {
			s.Pending = append(s.Pending, "Правила сайтов ещё не подтверждены браузером")
		} else if c.ext.left > 0 {
			s.Pending = append(s.Pending, "Остались открытые запрещённые вкладки: "+strconv.Itoa(c.ext.left))
		}
	}
	for id := range c.pol.blockedApps(nowMs()) {
		if procs[id] {
			s.Pending = append(s.Pending, appByID(id).Title+" ещё открыта. Ученику предложено закрыть.")
		}
	}
	slices.Sort(s.Pending)
	return s
}

func (c *Client) hasSiteRules() bool { return len(c.pol.webRules(nowMs())) > 0 }
