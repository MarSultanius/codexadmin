package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

const (
	coordPort = "47900" // ученик → преподаватель, TCP/TLS
	extAddr   = "127.0.0.1:47901"
	maxFrame  = 8 << 20
)

// Msg — единый конверт. Канал 1: координатор ↔ служба, канал 2: служба ↔ агент.
type Msg struct {
	T      string     `json:"t"`
	Policy *Policy    `json:"policy,omitempty"`
	Cmd    *Cmd       `json:"cmd,omitempty"`
	Ack    *Ack       `json:"ack,omitempty"`
	State  *State     `json:"state,omitempty"`
	Input  []Input    `json:"input,omitempty"`
	Enroll *Enroll    `json:"enroll,omitempty"`
	UI     *AgentUI   `json:"ui,omitempty"`
	Agent  *AgentInfo `json:"agent,omitempty"`
	Width  int        `json:"width,omitempty"`
	Mon    int        `json:"mon,omitempty"`
	Text   string     `json:"text,omitempty"`
	Data   []byte     `json:"data,omitempty"` // звук показа; Width — частота
}

type Cmd struct {
	ID      string            `json:"id"`
	Lesson  string            `json:"lesson"`
	Author  string            `json:"author"`
	Seat    int               `json:"seat"`
	Type    string            `json:"type"`
	Args    map[string]string `json:"args,omitempty"`
	Issued  int64             `json:"issued"`
	Expires int64             `json:"expires"`
}

const (
	stApplied  = "Применено"
	stPartial  = "Частично"
	stRejected = "Отклонено"
	stExpired  = "Истекло"
)

type Ack struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Reason string          `json:"reason,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

type State struct {
	Client  string   `json:"client"`
	Ver     int64    `json:"ver"`
	Session string   `json:"session"` // ok | nologin | locked
	Issues  []string `json:"issues"`  // почему место не готово
	Pending []string `json:"pending"` // что из правил ещё не выполнено
	App     string   `json:"app"`
	Domain  string   `json:"domain"`
	Sites   []string `json:"sites"`   // узлы, с которыми сейчас работают браузеры
	Blocked []string `json:"blocked"` // что закрыл режим «только разрешённые» за 5 минут
	Events  []Notice `json:"events"`
	Tech    Tech     `json:"tech"`
	Vol     int      `json:"vol"`
	Muted   bool     `json:"muted"`
	Mons    int      `json:"mons"`
	Tabs    int      `json:"tabs"`    // -1: расширения нет
	Notes   []string `json:"notes"`   // не мешает уроку, но важно знать
	Control string   `json:"control"` // "" | help | exclusive
	Left    int      `json:"left"`    // секунд до возврата ввода
	Need    string   `json:"need"`    // просьба ученика
	Asks    []string `json:"asks"`    // просьбы открыть сайт
	Poll    string   `json:"poll"`    // на какой опрос отвечен
	Vote    int      `json:"vote"`
}

// Notice — событие, связанное с правилами урока. Не доказательство списывания.
type Notice struct {
	At   int64  `json:"at"`
	Kind string `json:"kind"` // site | app
	Key  string `json:"key"`
	Text string `json:"text"`
}

type WinInfo struct {
	Pid    uint32 `json:"pid"`
	Active bool   `json:"active"`
	Min    bool   `json:"min"`
}

type Enroll struct {
	Token string `json:"token,omitempty"`
	Seat  int    `json:"seat,omitempty"`
	Pub   []byte `json:"pub,omitempty"`
	Cert  []byte `json:"cert,omitempty"`
	CA    []byte `json:"ca,omitempty"`
	Err   string `json:"err,omitempty"`
}

type Input struct {
	K    string  `json:"k"` // move | down | up | wheel | key | char
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	B    int     `json:"b"`
	VK   int     `json:"vk"`
	Down bool    `json:"down"`
	S    string  `json:"s"`
}

type AgentUI struct {
	Lesson  bool   `json:"lesson"`
	Profile string `json:"profile"`
	Ends    int64  `json:"ends"`
	Viewing bool   `json:"viewing"`
	Proxy   bool   `json:"proxy"`
	NoClip  bool   `json:"noclip"`
	Break   bool   `json:"break"`
	NoUSB   bool   `json:"nousb"`
}

type AgentInfo struct {
	Locked  bool      `json:"locked"`
	Bar     bool      `json:"bar"` // индикатор виден ученику
	App     string    `json:"app"`
	Control string    `json:"control"`
	Left    int       `json:"left"`
	Need    string    `json:"need"`
	Wins    []WinInfo `json:"wins"`
	Vol     int       `json:"vol"`
	Muted   bool      `json:"muted"`
	Mons    int       `json:"mons"`
	Proxy   bool      `json:"proxy"`
	USB     []string  `json:"usb"`   // флешки, которые ученик может открыть
	Touch   bool      `json:"touch"` // есть сенсорный экран
	Poll    string    `json:"poll"`
	Vote    int       `json:"vote"`
}

// link: [вид 1 байт][длина 4 байта][данные]. J — JSON, F — кадр JPEG.
type link struct {
	mu sync.Mutex
	r  io.Reader
	w  io.Writer
}

func (l *link) raw(kind byte, b []byte) error {
	buf := make([]byte, 5+len(b))
	buf[0] = kind
	binary.BigEndian.PutUint32(buf[1:], uint32(len(b)))
	copy(buf[5:], b)
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.w.Write(buf)
	return err
}

func (l *link) send(m Msg) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return l.raw('J', b)
}

func (l *link) recv() (m Msg, jpg []byte, err error) {
	var h [5]byte
	if _, err = io.ReadFull(l.r, h[:]); err != nil {
		return
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame || (h[0] != 'J' && h[0] != 'F') {
		return m, nil, errors.New("неверный пакет")
	}
	b := make([]byte, n)
	if _, err = io.ReadFull(l.r, b); err != nil {
		return
	}
	if h[0] == 'F' {
		return m, b, nil
	}
	return m, nil, json.Unmarshal(b, &m)
}
