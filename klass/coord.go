package main

import (
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"klass/slices"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const seatCount = 8

type Seat struct {
	Device string `json:"device"`
	Alias  string `json:"alias"`
}

type TRule struct {
	Rule
	Seats []int `json:"seats"`
}

type coordStore struct {
	CA, CAKey, Cert, Key []byte
	Seats                map[int]*Seat
	Ver                  int64
	Lesson               *Lesson // идущий урок переживает перезапуск консоли
	Rules                []TRule
	Cfg                  Config
	Users                []User
	MACs                 map[int]string
	Extra                map[int]int // дополнительные минуты места
}

type conn struct {
	*link
	c        net.Conn
	seat     int
	seen     time.Time
	state    State
	sent     int64 // отправленная версия правил
	frame    chan []byte
	fmu      sync.Mutex // один запрос кадра за раз
	acks     map[string]chan Ack
	pinged   time.Time
	rtt      int
	needAt   int64
	demoBusy atomic.Bool
	snd      chan Msg // звук показа: медленное место теряет куски, а не копит их
}

type Coord struct {
	mu      sync.Mutex
	dir     string
	user    string
	st      coordStore
	conns   map[int]*conn
	codes   map[string]pendingCode
	bad     int
	ctlSeat int
	uiSeen  time.Time
	jobs    []Job
	demo    *Demo
	poll    *Poll
	undo    *undoStep
	log     *Journal
}

type undoStep struct {
	lesson string
	flags  Lesson
	rules  []TRule
}

type pendingCode struct {
	seat  int
	alias string
	until time.Time
}

func newCoord(dir, user string) (*Coord, error) {
	c := &Coord{dir: dir, user: user, conns: map[int]*conn{}, codes: map[string]pendingCode{}, log: &Journal{dir: filepath.Join(dir, "journal")}}
	err := loadSecret(c.path(), &c.st)
	if errors.Is(err, os.ErrNotExist) {
		if err = c.initTrust(); err == nil {
			err = c.save()
		}
	}
	if err != nil {
		// Повреждённое хранилище не перезаписываем: в нём доверие всех мест.
		return nil, fmt.Errorf("хранилище %s: %w", c.path(), err)
	}
	if len(c.st.Cfg.Templates) == 0 {
		c.st.Cfg = defaultConfig()
	}
	if c.st.MACs == nil {
		c.st.MACs = map[int]string{}
	}
	if c.st.Extra == nil {
		c.st.Extra = map[int]int{}
	}
	return c, nil
}

func (c *Coord) path() string { return filepath.Join(c.dir, "coordinator.dat") }
func (c *Coord) save() error  { return saveSecret(c.path(), &c.st, false) }

func (c *Coord) initTrust() error {
	c.st.Seats = map[int]*Seat{}
	ck, k := newKey(), newKey()
	var err error
	if c.st.CA, err = issue("klass-ca", &ck.PublicKey, nil, ck); err != nil {
		return err
	}
	ca, err := x509.ParseCertificate(c.st.CA)
	if err != nil {
		return err
	}
	if c.st.Cert, err = issue(serverName, &k.PublicKey, ca, ck); err != nil {
		return err
	}
	if c.st.CAKey, err = x509.MarshalECPrivateKey(ck); err != nil {
		return err
	}
	c.st.Key, err = x509.MarshalECPrivateKey(k)
	return err
}

func localNet(a net.Addr) bool {
	t, ok := a.(*net.TCPAddr)
	return ok && (t.IP.IsPrivate() || t.IP.IsLoopback() || t.IP.IsLinkLocalUnicast())
}

func (c *Coord) listen(addr string) (net.Listener, error) {
	ca, err := x509.ParseCertificate(c.st.CA)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(c.st.Key)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{c.st.Cert, c.st.CA}, PrivateKey: key}},
		ClientAuth:   tls.VerifyClientCertIfGiven, // без сертификата доступна только привязка
		ClientCAs:    pool,
	}
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			if !localNet(raw.RemoteAddr()) {
				raw.Close()
				continue
			}
			go c.handle(tls.Server(raw, cfg))
		}
	}()
	return ln, nil
}

func (c *Coord) handle(t *tls.Conn) {
	defer t.Close()
	t.SetDeadline(time.Now().Add(15 * time.Second))
	if err := t.Handshake(); err != nil {
		c.log.add(Event{Type: "Подключение", Result: stRejected, Reason: "неверный сертификат"})
		return
	}
	l := &link{r: t, w: t}
	certs := t.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		c.handleEnroll(l)
		return
	}
	dev := certs[0].Subject.CommonName
	c.mu.Lock()
	seat := 0
	for n, s := range c.st.Seats {
		if s.Device == dev {
			seat = n
		}
	}
	if seat == 0 {
		c.mu.Unlock()
		c.log.add(Event{Type: "Подключение", Result: stRejected, Reason: "устройство отозвано"})
		return
	}
	k := &conn{link: l, c: t, seat: seat, seen: time.Now(), frame: make(chan []byte, 1), acks: map[string]chan Ack{}, snd: make(chan Msg, 8)}
	if old := c.conns[seat]; old != nil {
		old.c.Close()
	}
	c.conns[seat] = k
	c.mu.Unlock()
	gone := make(chan struct{})
	defer close(gone)
	go func() {
		for {
			select {
			case m := <-k.snd:
				k.send(m)
			case <-gone:
				return
			}
		}
	}()
	defer func() {
		c.mu.Lock()
		if c.conns[seat] == k {
			delete(c.conns, seat)
		}
		c.mu.Unlock()
	}()
	c.push(seat)
	for {
		t.SetDeadline(time.Now().Add(6 * time.Second))
		m, jpg, err := l.recv()
		if err != nil {
			return
		}
		if jpg != nil {
			select {
			case k.frame <- jpg:
			default:
			}
			continue
		}
		c.mu.Lock()
		k.seen = time.Now()
		if m.State != nil {
			if m.State.Need == "" {
				k.needAt = 0
			} else if k.state.Need == "" {
				k.needAt = nowMs()
			}
			k.state = *m.State
			c.vote(seat, m.State)
			if !k.pinged.IsZero() {
				k.rtt, k.pinged = int(time.Since(k.pinged).Milliseconds()), time.Time{}
			}
			if x := m.State.Tech.MAC; x != "" && c.st.MACs[seat] != x {
				c.st.MACs[seat] = x
				c.save()
			}
		}
		if m.Ack != nil {
			if ch := k.acks[m.Ack.ID]; ch != nil {
				ch <- *m.Ack
				delete(k.acks, m.Ack.ID)
			}
		}
		c.mu.Unlock()
	}
}

func (c *Coord) handleEnroll(l *link) {
	m, _, err := l.recv()
	if err != nil || m.Enroll == nil {
		return
	}
	e := m.Enroll
	cert, err := c.acceptEnroll(e)
	ev := Event{Type: "Привязка", Seat: e.Seat, Result: stApplied}
	r := &Enroll{Cert: cert, Seat: e.Seat}
	if err != nil {
		time.Sleep(time.Second)
		ev.Result, ev.Reason, r.Err = stRejected, err.Error(), err.Error()
	}
	c.log.add(ev)
	l.send(Msg{T: "enroll", Enroll: r})
}

func (c *Coord) acceptEnroll(e *Enroll) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p, ok := c.codes[e.Token]
	if !ok || time.Now().After(p.until) {
		if c.bad++; c.bad >= 20 { // подбор: сбрасываем все выданные коды
			c.codes, c.bad = map[string]pendingCode{}, 0
		}
		return nil, errors.New("код недействителен или истёк")
	}
	many := p.seat == 0 // код класса: место выбирает ученический ноутбук или берётся первое свободное
	if many {
		p.seat = e.Seat
		for n := 1; p.seat == 0 && n <= seatCount; n++ {
			if c.st.Seats[n] == nil {
				p.seat = n
			}
		}
		if p.seat < 1 || p.seat > seatCount {
			return nil, errors.New("свободных мест нет")
		}
	} else if e.Seat != 0 && p.seat != e.Seat {
		return nil, fmt.Errorf("код выдан для другого места")
	}
	e.Seat = p.seat
	if c.st.Seats[p.seat] != nil {
		return nil, errors.New("место уже занято, сначала отзовите устройство")
	}
	pub, err := x509.ParsePKIXPublicKey(e.Pub)
	if err != nil {
		return nil, errors.New("неверный ключ устройства")
	}
	if _, ok := pub.(*ecdsa.PublicKey); !ok {
		return nil, errors.New("неверный ключ устройства")
	}
	ca, err := x509.ParseCertificate(c.st.CA)
	if err != nil {
		return nil, err
	}
	ck, err := x509.ParseECPrivateKey(c.st.CAKey)
	if err != nil {
		return nil, err
	}
	dev := "dev-" + randHex(8)
	cert, err := issue(dev, pub, ca, ck)
	if err != nil {
		return nil, err
	}
	if !many {
		delete(c.codes, e.Token)
	}
	c.st.Seats[p.seat] = &Seat{Device: dev, Alias: p.alias}
	return cert, c.save()
}

func (c *Coord) newCode(seat int, alias string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if seat < 0 || seat > seatCount { // 0 — код для всего класса
		return "", errors.New("номер места от 1 до 8")
	}
	if c.st.Seats[seat] != nil {
		return "", errors.New("место уже занято, сначала отзовите устройство")
	}
	for t, p := range c.codes {
		if p.seat == seat {
			delete(c.codes, t)
		}
	}
	code, tok := makeCode(c.st.CA)
	life := 10 * time.Minute
	if seat == 0 {
		life = 2 * time.Hour
	}
	c.codes[tok] = pendingCode{seat, alias, time.Now().Add(life)}
	return code, nil
}

func (c *Coord) revoke(seat int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.st.Lesson != nil {
		return errors.New("сначала завершите урок")
	}
	delete(c.st.Seats, seat)
	if k := c.conns[seat]; k != nil {
		k.c.Close()
	}
	return c.save()
}

// policyFor собирает снимок правил места. Вызывать под c.mu.
func (c *Coord) policyFor(seat int) *Policy {
	p := &Policy{Ver: c.st.Ver, Now: nowMs(), Lesson: c.st.Lesson, Rules: []Rule{}}
	if p.Lesson != nil {
		l := *p.Lesson // у места может быть своё время окончания
		l.Ends += int64(c.st.Extra[seat]) * 60000
		p.Lesson = &l
		for _, r := range c.st.Rules {
			if slices.Contains(r.Seats, seat) {
				p.Rules = append(p.Rules, r.Rule)
			}
		}
	}
	return p
}

func (c *Coord) push(seats ...int) {
	for _, n := range seats {
		c.mu.Lock()
		k := c.conns[n]
		p := c.policyFor(n)
		if k != nil {
			k.sent = p.Ver
		}
		c.mu.Unlock()
		if k != nil {
			k.send(Msg{T: "policy", Policy: p})
		}
	}
}

// change меняет урок или правила, сохраняет и рассылает новую версию всем.
func (c *Coord) change(f func() error) error {
	c.mu.Lock()
	if err := f(); err != nil {
		c.mu.Unlock()
		return err
	}
	c.st.Ver++ // растёт даже при переводе часов назад
	if n := nowMs(); n > c.st.Ver {
		c.st.Ver = n
	}
	err := c.save()
	c.mu.Unlock()
	c.push(allSeats()...)
	return err
}

func allSeats() []int { return []int{1, 2, 3, 4, 5, 6, 7, 8} }

var errNoLesson = errors.New("урок не начат")

// start начинает урок по сценарию. Если урок уже идёт и change, сценарий меняется, а время и личные правила остаются.
func (c *Coord) start(t Template, change bool) error {
	c.mu.Lock()
	rules, err := c.st.Cfg.rules(t)
	cur := c.st.Lesson
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if t.AppsOnly && len(t.Apps) == 0 {
		return errors.New("выберите хотя бы одну разрешённую программу")
	}
	l := Lesson{Profile: t.Name, Strict: t.Strict, NetOff: t.NetOff, AppsOnly: t.AppsOnly, NoClip: t.NoClip, NoUSB: t.NoUSB, NoDown: t.NoDown, NoExt: t.NoExt, MaxTabs: t.MaxTabs}
	if cur == nil || !change {
		return c.begin(l, t.Minutes, rules)
	}
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		c.remember()
		l.ID, l.Teacher, l.Ends = c.st.Lesson.ID, c.st.Lesson.Teacher, c.st.Lesson.Ends
		for i := range rules {
			if err := c.prepRule(&rules[i], &l); err != nil {
				return err
			}
		}
		for _, r := range c.st.Rules {
			if r.Cat == "" {
				rules = append(rules, r)
			}
		}
		c.st.Lesson, c.st.Rules = &l, rules
		c.log.add(Event{Author: c.user, Lesson: l.ID, Type: "Сменить сценарий: " + l.Profile, Result: stApplied})
		return nil
	})
}

// remember запоминает правила для «Отменить». Под c.mu.
func (c *Coord) remember() {
	c.undo = &undoStep{c.st.Lesson.ID, *c.st.Lesson, slices.Clone(c.st.Rules)}
}

func (c *Coord) undoLast() error {
	return c.change(func() error {
		u := c.undo
		if u == nil || c.st.Lesson == nil || c.st.Lesson.ID != u.lesson {
			return errors.New("отменять нечего")
		}
		l := u.flags
		l.Ends = c.st.Lesson.Ends
		c.st.Lesson, c.st.Rules, c.undo = &l, u.rules, nil
		c.log.add(Event{Author: c.user, Lesson: l.ID, Type: "Отменить последнее действие", Result: stApplied})
		return nil
	})
}

func (c *Coord) setBreak(on bool) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		l := *c.st.Lesson
		l.Break = on
		c.st.Lesson = &l
		c.log.add(Event{Author: c.user, Lesson: l.ID, Type: map[bool]string{true: "Перемена", false: "Конец перемены"}[on], Result: stApplied})
		return nil
	})
}

func (c *Coord) extra(seat, minutes int) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		if seat < 1 || seat > seatCount || minutes < 1 || c.st.Extra[seat]+minutes > 180 {
			return errors.New("дополнительное время от 1 до 180 минут")
		}
		c.st.Extra[seat] += minutes
		c.log.add(Event{Author: c.user, Lesson: c.st.Lesson.ID, Seat: seat, Type: fmt.Sprintf("Дополнительное время: %d мин", minutes), Result: stApplied})
		return nil
	})
}

// lastEnd — когда заканчивает последнее место. Под c.mu.
func (c *Coord) lastEnd() int64 {
	x := 0
	for _, m := range c.st.Extra {
		if m > x {
			x = m
		}
	}
	return c.st.Lesson.Ends + int64(x)*60000
}

func (c *Coord) who() string       { c.mu.Lock(); defer c.mu.Unlock(); return c.user }
func (c *Coord) whoLocked() string { return c.user }

func (c *Coord) begin(l Lesson, minutes int, rules []TRule) error {
	if minutes < 1 || minutes > 600 {
		return errors.New("длительность от 1 до 600 минут")
	}
	return c.change(func() error {
		if c.st.Lesson != nil {
			return errors.New("урок уже идёт")
		}
		l.ID, l.Teacher, l.Ends = randHex(6), c.user, nowMs()+int64(minutes)*60000
		for i := range rules {
			if err := c.prepRule(&rules[i], &l); err != nil {
				return err
			}
		}
		c.st.Lesson, c.st.Rules, c.st.Extra, c.undo = &l, rules, map[int]int{}, nil
		c.log.add(Event{Author: c.user, Lesson: l.ID, Type: "Начать урок: " + l.Profile, Result: stApplied, Until: l.Ends})
		return nil
	})
}

func (c *Coord) prepRule(r *TRule, l *Lesson) error {
	if len(r.Seats) == 0 {
		return errors.New("не выбраны места")
	}
	for _, n := range r.Seats {
		if n < 1 || n > seatCount {
			return errors.New("нет такого места")
		}
	}
	slices.Sort(r.Seats)
	r.Seats = slices.Compact(r.Seats)
	switch len(r.Seats) {
	case 1:
		r.Scope = "seat"
	case seatCount:
		r.Scope = "lesson"
	default:
		r.Scope = "group"
	}
	if len(r.Reason) > 300 {
		return errors.New("слишком длинная причина")
	}
	r.ID = "r" + randHex(4)
	// Срок фиксируем сразу: продление урока его не сдвинет.
	if r.Until != 0 {
		end := l.Ends
		if c.st.Lesson != nil {
			end = c.lastEnd()
		}
		if r.Until > end {
			r.Until = end
		}
	}
	return validateRule(r.Rule)
}

func (c *Coord) addRule(r TRule, minutes int) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		if minutes < 0 {
			return errors.New("неверный срок")
		}
		if minutes > 0 {
			r.Until = nowMs() + int64(minutes)*60000
		}
		if err := c.prepRule(&r, c.st.Lesson); err != nil {
			return err
		}
		c.remember()
		c.st.Rules = append(slices.Clone(c.st.Rules), r)
		for _, n := range r.Seats {
			c.log.add(Event{Author: c.user, Lesson: c.st.Lesson.ID, Seat: n, Type: "Правило: " + r.Effect, Rule: r.ID, Until: r.Until, Result: "Отправлено"})
		}
		return nil
	})
}

func (c *Coord) addCat(name string, seats []int, minutes int) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		k := c.st.Cfg.cat(name)
		if k == nil {
			return errors.New("нет такой категории")
		}
		rs := slices.Clone(c.st.Rules)
		for _, s := range k.Sites {
			m, t, err := siteTarget(s)
			if err != nil {
				return err
			}
			r := TRule{Rule: Rule{Kind: "site", Effect: "block", Match: m, Target: t, Reason: name + ": запрещено"}, Seats: slices.Clone(seats)}
			r.Cat = fmt.Sprintf("%s, места %v", name, seats)
			if minutes > 0 {
				r.Until = nowMs() + int64(minutes)*60000
			}
			if err = c.prepRule(&r, c.st.Lesson); err != nil {
				return err
			}
			rs = append(rs, r)
		}
		c.remember()
		c.st.Rules = rs
		c.log.add(Event{Author: c.user, Lesson: c.st.Lesson.ID, Type: "Запрет категории: " + name, Result: "Отправлено"})
		return nil
	})
}

func (c *Coord) dropRule(id string) error {
	return c.change(func() error {
		n := len(c.st.Rules)
		left := slices.DeleteFunc(slices.Clone(c.st.Rules), func(r TRule) bool { return r.ID == id || (r.Cat != "" && "cat:"+r.Cat == id) })
		if len(left) == n {
			return errors.New("правило не найдено")
		}
		if c.st.Lesson != nil {
			c.remember()
		}
		c.st.Rules = left
		c.log.add(Event{Author: c.user, Type: "Отмена правила", Rule: id, Result: stApplied})
		return nil
	})
}

func (c *Coord) extend(minutes int) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		if minutes < 1 || minutes > 120 {
			return errors.New("продление от 1 до 120 минут")
		}
		l := *c.st.Lesson
		l.Ends += int64(minutes) * 60000
		c.st.Lesson = &l
		c.log.add(Event{Author: c.user, Lesson: l.ID, Type: "Продление урока", Until: l.Ends, Result: stApplied})
		return nil
	})
}

func (c *Coord) end(reason string) error {
	return c.change(func() error {
		if c.st.Lesson == nil {
			return errNoLesson
		}
		c.log.add(Event{Author: c.user, Lesson: c.st.Lesson.ID, Type: "Завершить урок", Reason: reason, Result: stApplied})
		c.st.Lesson, c.st.Rules, c.ctlSeat, c.demo, c.poll, c.undo = nil, nil, 0, nil, nil, nil
		c.st.Extra = map[int]int{}
		return nil
	})
}

var cmdTypes = []string{"listTabs", "closeTab", "openURL", "closeApp", "attention", "attentionOff", "message", "control", "handDown",
	"closeOthers", "listApps", "launch", "volume", "askShare", "filePut", "fileList", "fileGet", "power", "poll", "pollOff", "update"}

// command отправляет разовую команду и ждёт подтверждения. Отключённому месту
// она не достаётся и позже не воспроизводится.
func (c *Coord) command(seat int, typ string, args map[string]string) Ack {
	a := c.quiet(seat, typ, args)
	if typ != "listTabs" && typ != "listApps" {
		c.mu.Lock()
		e := Event{Author: c.user, Seat: seat, Type: typ, Result: a.Status, Reason: a.Reason}
		if c.st.Lesson != nil {
			e.Lesson = c.st.Lesson.ID
		}
		c.mu.Unlock()
		c.log.add(e)
	}
	return a
}

func (c *Coord) quiet(seat int, typ string, args map[string]string) Ack {
	fail := func(s string) Ack { return Ack{Status: stRejected, Reason: s} }
	if !slices.Contains(cmdTypes, typ) {
		return fail("неизвестная команда")
	}
	c.mu.Lock()
	k, l := c.conns[seat], c.st.Lesson
	if l == nil && slices.Contains(anytime, typ) {
		l = &Lesson{}
	}
	if l == nil || k == nil {
		c.mu.Unlock()
		if l == nil {
			return fail("урок не начат")
		}
		return fail("нет связи")
	}
	if typ == "control" && args["mode"] != "" {
		if prev := c.ctlSeat; prev != 0 && prev != seat {
			c.mu.Unlock()
			return fail(fmt.Sprintf("сначала верните управление на месте %02d", prev))
		}
		c.ctlSeat = seat
	}
	n := nowMs()
	cmd := &Cmd{ID: randHex(8), Lesson: l.ID, Author: c.user, Seat: seat, Type: typ, Args: args, Issued: n, Expires: n + 10000}
	ch := make(chan Ack, 1)
	k.acks[cmd.ID] = ch
	c.mu.Unlock()
	a := Ack{Status: stExpired, Reason: "место не ответило за 12 с"}
	if k.send(Msg{T: "cmd", Cmd: cmd}) != nil {
		a = fail("нет связи")
	} else {
		select {
		case a = <-ch:
		case <-time.After(12 * time.Second):
		}
	}
	c.mu.Lock()
	delete(k.acks, cmd.ID)
	if typ == "control" && c.ctlSeat == seat && (args["mode"] == "" || a.Status != stApplied) {
		c.ctlSeat = 0
	}
	c.mu.Unlock()
	return a
}

func (c *Coord) getFrame(seat, width, mon int) ([]byte, error) {
	c.mu.Lock()
	k, l := c.conns[seat], c.st.Lesson
	c.mu.Unlock()
	if l == nil {
		return nil, errNoLesson
	}
	if k == nil {
		return nil, errors.New("нет связи")
	}
	k.fmu.Lock()
	defer k.fmu.Unlock()
	select { // опоздавший кадр прошлого запроса не показываем
	case <-k.frame:
	default:
	}
	if err := k.send(Msg{T: "frame", Width: width, Mon: mon}); err != nil {
		return nil, err
	}
	select {
	case b := <-k.frame:
		if len(b) == 0 {
			return nil, errors.New("экран закрыт")
		}
		return b, nil
	case <-time.After(2 * time.Second):
		return nil, errors.New("нет кадра")
	}
}

func (c *Coord) input(seat int, in []Input) {
	c.mu.Lock()
	k := c.conns[seat]
	ok := c.ctlSeat == seat && c.st.Lesson != nil
	c.mu.Unlock()
	if ok && k != nil {
		k.send(Msg{T: "input", Input: in})
	}
}

// tick: раз в секунду — пульс, конец урока, возврат ввода.
func (c *Coord) tick(locked bool) {
	c.mu.Lock()
	ended := c.st.Lesson != nil && nowMs() >= c.lastEnd()
	release := 0
	if c.ctlSeat != 0 && (locked || time.Since(c.uiSeen) > 3*time.Second) {
		release = c.ctlSeat
	}
	if k := c.conns[c.ctlSeat]; c.ctlSeat != 0 && k == nil {
		c.ctlSeat = 0
	}
	var ks []*conn
	var stale []int
	for n, k := range c.conns {
		ks = append(ks, k)
		if k.sent != c.st.Ver {
			stale = append(stale, n)
		}
	}
	c.mu.Unlock()
	c.mu.Lock()
	for _, k := range ks {
		k.pinged = time.Now()
	}
	c.mu.Unlock()
	for _, k := range ks {
		go k.send(Msg{T: "ping"})
	}
	c.push(stale...)
	if release != 0 {
		go c.command(release, "control", map[string]string{"mode": ""})
	}
	if ended {
		c.end("время вышло")
	}
}
