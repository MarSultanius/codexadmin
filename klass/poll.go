package main

import (
	"errors"
	"strconv"
	"strings"
	"sync"
)

// Poll — короткий опрос. Живёт только в памяти и заканчивается вместе с уроком.
type Poll struct {
	ID    string      `json:"id"`
	Q     string      `json:"q"`
	Opts  []string    `json:"opts"`
	Seats []int       `json:"seats"`
	Votes map[int]int `json:"votes"` // место → номер варианта с единицы
}

func (p *Poll) validate() error {
	if p.Q = strings.TrimSpace(p.Q); p.Q == "" || len(p.Q) > 400 {
		return errors.New("напишите вопрос, до 200 символов")
	}
	if len(p.Opts) < 2 || len(p.Opts) > 6 {
		return errors.New("нужно от 2 до 6 вариантов")
	}
	for _, o := range p.Opts {
		if o == "" || len(o) > 160 || strings.ContainsAny(o, "\r\n") {
			return errors.New("вариант ответа до 80 символов")
		}
	}
	return nil
}

func (c *Coord) startPoll(p Poll) (map[int]Ack, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if len(p.Seats) == 0 {
		return nil, errors.New("не выбраны места")
	}
	p.ID, p.Votes = randHex(5), map[int]int{}
	c.mu.Lock()
	if c.st.Lesson == nil {
		c.mu.Unlock()
		return nil, errNoLesson
	}
	old := c.poll
	c.poll = &p
	c.mu.Unlock()
	if old != nil {
		c.sendAll(old.Seats, "pollOff", nil)
	}
	return c.sendAll(p.Seats, "poll", map[string]string{"id": p.ID, "q": p.Q, "opts": strings.Join(p.Opts, "\n")}), nil
}

func (c *Coord) stopPoll() {
	c.mu.Lock()
	p := c.poll
	c.poll = nil
	c.mu.Unlock()
	if p != nil {
		c.sendAll(p.Seats, "pollOff", nil)
	}
}

// sendAll выполняет команду на всех местах сразу: ошибка одного не задерживает остальных.
func (c *Coord) sendAll(seats []int, typ string, args map[string]string) map[int]Ack {
	out := map[int]Ack{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, n := range seats {
		wg.Add(1)
		n := n
		go func() {
			defer wg.Done()
			r := c.command(n, typ, args)
			mu.Lock()
			out[n] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// vote запоминает ответ места. Под c.mu.
func (c *Coord) vote(seat int, s *State) {
	if p := c.poll; p != nil && s.Poll == p.ID && s.Vote >= 1 && s.Vote <= len(p.Opts) {
		p.Votes[seat] = s.Vote
	}
}

// ---- окно ученика ----

type pollView struct {
	id, q string
	opts  []string
	vote  int
}

const pollW, pollTop, pollRow = 620, 130, 58

func (a *agentProc) showPoll(args map[string]string) Ack {
	p := Poll{Q: args["q"], Opts: strings.Split(args["opts"], "\n")}
	if err := p.validate(); err != nil || args["id"] == "" {
		return Ack{Status: stRejected, Reason: "неверный опрос"}
	}
	a.mu.Lock()
	a.poll = pollView{id: args["id"], q: p.Q, opts: p.Opts}
	a.mu.Unlock()
	call(u32, "PostMessageW", a.ask, wmPoll, uintptr(len(p.Opts)), 0)
	return Ack{Status: stApplied}
}

func (a *agentProc) hidePoll() { call(u32, "PostMessageW", a.ask, wmPoll, 0, 0) }

func (a *agentProc) paintPoll(dc uintptr, r rect) {
	a.mu.Lock()
	p := a.poll
	a.mu.Unlock()
	a.draw(dc, r, 0x262A1D, "", 10, false)
	q := rect{int32(a.px(24)), int32(a.px(18)), r.R - int32(a.px(24)), int32(a.px(pollTop - 8))}
	a.text(dc, q, p.q, 20, 0x10|0x1|0x800|0x8000)
	for i, o := range p.opts {
		y := a.px(pollTop + i*pollRow)
		a.draw(dc, rect{int32(a.px(24)), int32(y), r.R - int32(a.px(24)), int32(y + a.px(pollRow-10))}, 0x4A5A1C, strconv.Itoa(i+1)+". "+o, 17, false)
	}
}

// clickPoll: поток окна.
func (a *agentProc) clickPoll(l uintptr) {
	y := int(int16(l>>16)) - a.px(pollTop)
	a.mu.Lock()
	defer a.mu.Unlock()
	if i := y / a.px(pollRow); y >= 0 && i < len(a.poll.opts) {
		a.poll.vote = i + 1
		a.say("Ответ принят: "+a.poll.opts[i], 4)
		a.hidePoll()
	}
}

func (a *agentProc) placePoll(n int) {
	if n == 0 {
		call(u32, "ShowWindow", a.ask, 0)
		return
	}
	w, h := a.px(pollW), a.px(pollTop+n*pollRow+14)
	call(u32, "SetWindowPos", a.ask, ^uintptr(0), uintptr((metric(0)-w)/2), uintptr((metric(1)-h)/2), uintptr(w), uintptr(h), 0x10|0x40)
	call(u32, "InvalidateRect", a.ask, 0, 0)
}
