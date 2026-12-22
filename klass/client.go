package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"klass/slices"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const version = "0.3"

type ClientCfg struct {
	Server        string // имя или адрес ноутбука преподавателя с портом
	Seat          int
	CA, Cert, Key []byte
	Student       string // учебная учётная запись; в других сеансах агент не запускается
	ExtID         string
	Base          []Rule // базовые запреты организации, меняет администратор
	Net           bool   // управлять брандмауэром, сетью и питанием; false в режиме разработки
	Admin         bool   // ученик работает с правами администратора: защита неполная
}

// Agent — процесс в сеансе ученика: экран, ввод, индикатор.
type Agent interface{ send(Msg) error }
type rawAgent interface{ raw(byte, []byte) error }

type savedPolicy struct {
	Saved  int64
	Policy Policy
}

type Client struct {
	mu         sync.Mutex
	dir        string
	cfg        ClientCfg
	pol        Policy
	mono       map[string]time.Time // сроки по монотонным часам: перевод часов их не сдвинет
	since      map[string]time.Time // когда запрет программы вступил в силу
	seen       map[string]int64     // выполненные команды → срок хранения
	online     bool
	clockBad   bool
	srv        *link
	agent      Agent
	ainfo      AgentInfo
	session    string // ok | nologin
	viewed     time.Time
	acks       map[string]chan Ack
	asks       []string
	ext        extState
	apps       *appWatch
	net        netFilter
	sid        string // SID ученика, для поиска его браузеров
	events     []Notice
	strictHits map[string]int64
	openBanned []string
	tech       Tech
	mac        string
	lockErr    string
	touchMu    sync.Mutex
	touchHold  time.Time // касания выключены, управление ещё подтверждается
	updMu      sync.Mutex
	upd        []byte
}

func newClient(dir string, cfg ClientCfg) *Client {
	c := &Client{dir: dir, cfg: cfg, session: "nologin", since: map[string]time.Time{}, seen: map[string]int64{},
		acks: map[string]chan Ack{}, apps: newAppWatch()}
	c.net.conns, c.net.sites, c.strictHits = map[*tunnel]struct{}{}, map[string]int64{}, map[string]int64{}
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
	go c.recheck()
}

func (c *Client) tellAgent() {
	if c.agent == nil {
		return
	}
	u := &AgentUI{Viewing: c.online && time.Since(c.viewed) < 5*time.Second}
	if l := c.pol.Lesson; l != nil {
		u.Lesson, u.Profile, u.Ends, u.NoClip, u.Break = true, l.Profile, l.Ends, l.NoClip, l.Break
		u.NoUSB = l.NoUSB && !l.Break
	}
	u.Proxy = c.cfg.Net && c.wantNet()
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
		t := time.NewTicker(100 * time.Millisecond)
		go func() {
			var probe techProbe
			for {
				x := probe.read()
				c.mu.Lock()
				x.MAC = c.mac
				c.tech = x
				c.mu.Unlock()
				select {
				case <-stop:
					return
				case <-time.After(5 * time.Second):
				}
			}
		}()
		go func() { // netsh медленный и не должен задерживать остальное
			for {
				c.syncNet()
				c.syncLocks()
				c.syncTouch()
				select {
				case <-stop:
					return
				case <-time.After(1500 * time.Millisecond):
				}
			}
		}()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			c.mu.Lock()
			hurry := c.pol.Lesson != nil && c.pol.Lesson.AppsOnly
			if i%3 != 0 && !hurry { // чаще смотрим только на контрольной
				c.mu.Unlock()
				continue
			}
			c.expire()
			if i%9 == 0 {
				c.tellAgent()
			}
			c.mu.Unlock()
			c.watchApps()
		}
	}()
	for {
		if err := c.session1(stop); err != nil {
			log.Println("связь:", err)
			c.rediscover()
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
	c.srv, c.online, c.mac = l, true, macTo(t.LocalAddr())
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
		m, jpg, err := l.recv()
		if err != nil {
			return err
		}
		if jpg != nil {
			c.mu.Lock()
			a, on := c.agent, c.pol.Lesson != nil
			c.mu.Unlock()
			if r, ok := a.(rawAgent); ok && on {
				r.raw('F', jpg)
			}
			continue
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
	case "demo":
		if a != nil && (lesson || m.Text == "off") {
			a.send(m)
		}
	case "snd":
		if lesson && a != nil {
			a.send(m)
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
	case slices.Contains(anytime, cmd.Type):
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
		if c.extAlive() {
			return c.extCall(cmd.Type, arg)
		}
		// Без расширения ссылку открывает браузер по умолчанию.
	case "listTabs", "closeTab", "closeOthers":
		return c.extCall(cmd.Type, arg)
	case "closeApp":
		return c.closeApp(arg["app"])
	case "listApps":
		c.mu.Lock()
		w := c.ainfo.Wins
		c.mu.Unlock()
		b, _ := json.Marshal(c.apps.list(w))
		return Ack{Status: stApplied, Data: b}
	case "power":
		return c.power(arg["op"], cmd)
	case "update":
		return c.takeUpdate(arg)
	case "message", "attention":
		if len(arg["text"]) > 1000 {
			return rej("слишком длинный текст")
		}
	case "control":
		if m := arg["mode"]; m != "" && m != "help" && m != "exclusive" {
			return rej("неизвестный режим")
		}
		c.mu.Lock()
		touch := c.ainfo.Touch && arg["mode"] == "exclusive"
		c.mu.Unlock()
		if touch {
			if err := c.touchOff(); err != nil {
				return rej("есть сенсорный экран: " + err.Error() + ". Доступна совместная помощь")
			}
			c.mu.Lock()
			c.touchHold = time.Now().Add(15 * time.Second)
			c.mu.Unlock()
		}
	}
	if a == nil || session != "ok" {
		return rej("ученик не вошёл в учебную учётную запись")
	}
	wait := 6 * time.Second
	if cmd.Type == "askShare" {
		wait = 10 * time.Second
	}
	return c.askAgent(Msg{T: "cmd", Cmd: &cmd}, cmd.ID, wait)
}

func (c *Client) extAlive() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Since(c.ext.last) < 40*time.Second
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
	if m.T == "ask" && hostRe.MatchString(m.Text) {
		c.ask(m.Text)
	}
	if m.Ack != nil {
		if ch := c.acks[m.Ack.ID]; ch != nil {
			ch <- *m.Ack
			delete(c.acks, m.Ack.ID)
		}
	}
}

func (c *Client) state() State {
	procs, sites := c.apps.running(), c.net.recent()
	c.net.mu.Lock()
	fwErr := c.net.fwErr
	c.net.mu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := State{Client: version, Ver: c.pol.Ver, Session: c.session, Issues: []string{}, Pending: []string{}, App: c.ainfo.App,
		Domain: c.ext.host, Control: c.ainfo.Control, Left: c.ainfo.Left, Need: c.ainfo.Need, Asks: slices.Clone(c.asks),
		Events: slices.Clone(c.events), Tech: c.tech, Vol: c.ainfo.Vol, Muted: c.ainfo.Muted, Mons: c.ainfo.Mons, Poll: c.ainfo.Poll, Vote: c.ainfo.Vote, Tabs: -1, Notes: []string{}, Blocked: []string{}, Sites: []string{}}
	if c.pol.Lesson != nil {
		s.Sites = sites
	}
	for h, at := range c.strictHits {
		if nowMs()-at < 300000 {
			s.Blocked = append(s.Blocked, h)
		} else {
			delete(c.strictHits, h)
		}
	}
	slices.Sort(s.Blocked)
	ext := time.Since(c.ext.last) < 40*time.Second
	if ext {
		s.Tabs = c.ext.tabs
	}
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
		if c.cfg.Admin {
			s.Notes = append(s.Notes, "Ученик работает с правами администратора и может отключить программу.")
		}
		if c.wantNet() {
			if c.cfg.Net && !c.ainfo.Proxy && !c.ainfo.Locked {
				s.Pending = append(s.Pending, "Сетевой фильтр включается")
			}
			if fwErr != "" {
				s.Issues = append(s.Issues, fwErr)
			}
			if !c.cfg.Net {
				s.Notes = append(s.Notes, "Режим разработки: брандмауэр и настройки сети не меняются.")
			}
		}
	}
	if l := c.pol.Lesson; l != nil && !l.Break {
		if c.lockErr != "" {
			s.Issues = append(s.Issues, c.lockErr)
		}
		if l.NoUSB && c.cfg.Net {
			for _, d := range c.ainfo.USB {
				s.Pending = append(s.Pending, "Флешка "+d+" ещё доступна. Попросите её вынуть.")
			}
		}
		if (l.NoDown || l.NoExt) && (procs["firefox"] || procs["opera"] || procs["ie"]) {
			s.Issues = append(s.Issues, "Запрет загрузок и расширений не действует в Firefox, Opera и Internet Explorer. Запретите эти браузеры или закройте их.")
		}
		if l.MaxTabs > 0 && !ext {
			s.Issues = append(s.Issues, "Предел числа вкладок требует расширения в браузере.")
		}
	}
	if ext && (c.wantNet() || c.maxTabs() > 0) { // расширение необязательно, но если работает, его ответ проверяем
		if h := c.ext.want(c.pol.webRules(nowMs()), c.maxTabs()); c.ext.ver != h {
			s.Pending = append(s.Pending, "Правила сайтов ещё не подтверждены браузером")
		} else if c.ext.left > 0 {
			s.Pending = append(s.Pending, "Остались открытые запрещённые вкладки: "+strconv.Itoa(c.ext.left))
		}
	}
	if !ext {
		for _, r := range c.pol.active(nowMs()) {
			if r.Kind == "site" && (r.Match == "path" || r.Match == "url") {
				s.Issues = append(s.Issues, "Правило для отдельной страницы требует расширения в браузере. Без него действуют правила для целых сайтов.")
				break
			}
		}
	}
	for _, t := range c.openBanned {
		s.Pending = append(s.Pending, t+" ещё открыта. Ученику предложено закрыть.")
	}
	slices.Sort(s.Pending)
	return s
}

// event добавляет событие для преподавателя, повторы за минуту объединяет. Под c.mu.
func (c *Client) event(kind, key, text string) bool {
	now := nowMs()
	for i := range c.events {
		if e := &c.events[i]; e.Kind == kind && e.Key == key && now-e.At < 60000 {
			return false
		}
	}
	c.events = append(c.events, Notice{now, kind, key, text})
	if len(c.events) > 15 {
		c.events = slices.Clone(c.events[len(c.events)-15:])
	}
	return true
}

func (c *Client) siteBlocked(host string, r *WebRule) {
	c.mu.Lock()
	a := c.agent
	if r.Rule == "strict" { // сюда попадают и вспомогательные узлы страниц, поэтому без уведомлений
		if len(c.strictHits) < 200 && hostRe.MatchString(host) {
			c.strictHits[host] = nowMs()
		}
		c.mu.Unlock()
		if a != nil {
			a.send(Msg{T: "blocked", Text: host})
		}
		return
	}
	fresh := c.event("site", host, "Доступ ограничен: "+host)
	c.mu.Unlock()
	if a != nil && fresh {
		t := host + " закрыт"
		if r.Until != 0 {
			t += " до " + time.UnixMilli(r.Until).Format("15:04")
		}
		a.send(Msg{T: "blocked", Text: host})
		a.send(Msg{T: "note", Text: t + ". " + r.Reason})
	}
}

func (c *Client) ask(host string) { // под c.mu
	if !slices.Contains(c.asks, host) && len(c.asks) < 5 {
		c.asks = append(c.asks, clip(host, 253))
	}
}

// Команды, которые доступны и вне урока. Экран, ввод и файлы сюда не входят.
var anytime = []string{"power", "update"}

func (c *Client) power(op string, cmd Cmd) Ack {
	rej := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	if !c.cfg.Net {
		return rej("в режиме разработки питание не меняется")
	}
	run := func(a ...string) Ack {
		if err := hidden("shutdown", a...).Run(); err != nil {
			return rej("Windows отклонила команду")
		}
		return Ack{Status: stApplied}
	}
	const text = "Преподаватель завершает работу компьютера через минуту. Сохрани работу."
	switch op { // без /f: программа с несохранённой работой остановит выключение
	case "shutdown":
		return run("/s", "/t", "60", "/c", text)
	case "restart":
		return run("/r", "/t", "60", "/c", text)
	case "cancel":
		return run("/a")
	case "lock", "sleep":
		id := randHex(6)
		return c.askAgent(Msg{T: "cmd", Cmd: &Cmd{ID: id, Type: op}}, id, 5*time.Second)
	}
	return rej("неизвестная команда")
}
