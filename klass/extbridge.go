package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Постоянный ID задан полем key в ext/manifest.json.
const devExtID = "jfdjmkbbgbmcoikkopobhlnapkkeploc"

type extCmd struct {
	ID   string            `json:"id"`
	Type string            `json:"type"`
	Args map[string]string `json:"args,omitempty"`
}

type extState struct {
	last  time.Time
	ver   string // какие правила расширение подтвердило
	left  int
	host  string
	queue []extCmd
	wake  chan struct{}
}

func (e *extState) poke() { close(e.wake); e.wake = make(chan struct{}) }

func (e *extState) want(rs []WebRule) string {
	b, _ := json.Marshal(rs)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

func (e *extState) issues(procs map[string]bool) []string {
	switch {
	case time.Since(e.last) < 40*time.Second:
		return nil
	case procs["edge"]:
		return []string{"Расширение в Edge не отвечает. Проверьте, что оно включено."}
	case e.last.IsZero():
		return []string{"Edge ещё не открывали. Откройте его один раз для проверки."}
	}
	return nil
}

// extCall ставит команду расширению и ждёт результат.
func (c *Client) extCall(typ string, args map[string]string) Ack {
	id := randHex(6)
	ch := make(chan Ack, 1)
	c.mu.Lock()
	if time.Since(c.ext.last) > 40*time.Second {
		c.mu.Unlock()
		return Ack{Status: stRejected, Reason: "Edge закрыт или расширение не отвечает"}
	}
	c.acks[id] = ch
	c.ext.queue = append(c.ext.queue, extCmd{id, typ, args})
	c.ext.poke()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.acks, id)
		c.ext.queue = slices.DeleteFunc(c.ext.queue, func(q extCmd) bool { return q.ID == id })
		c.mu.Unlock()
	}()
	select {
	case a := <-ch:
		return a
	case <-time.After(6 * time.Second):
		return Ack{Status: stExpired, Reason: "браузер не ответил"}
	}
}

// extHandler — мост к расширению на 127.0.0.1.
// shortcut: другая программа ученика может подделать Origin и ответы браузера (не снять запрет, а исказить статус); перейти на native messaging с проверкой процесса до сдачи.
func (c *Client) extHandler() http.Handler {
	mux := http.NewServeMux()
	handle := func(path string, f func(b []byte) (any, error)) {
		mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Origin") != "chrome-extension://"+c.cfg.ExtID || r.Host != extAddr {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
			if err == nil {
				var out any
				if out, err = f(b); err == nil {
					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(out)
					return
				}
			}
			http.Error(w, "bad request", http.StatusBadRequest)
		})
	}
	handle("/poll", func(b []byte) (any, error) {
		var q struct {
			Ver  string `json:"ver"`
			Left int    `json:"left"`
			Host string `json:"host"`
		}
		if err := json.Unmarshal(b, &q); err != nil {
			return nil, err
		}
		type reply struct {
			Ver   string    `json:"ver"`
			Rules []WebRule `json:"rules"`
			Cmds  []extCmd  `json:"cmds"`
		}
		stop := time.After(15 * time.Second)
		for {
			c.mu.Lock()
			c.ext.last, c.ext.ver, c.ext.left, c.ext.host = time.Now(), q.Ver, q.Left, clip(q.Host, 253)
			rs := c.pol.webRules(nowMs())
			r := reply{c.ext.want(rs), rs, c.ext.queue}
			wake := c.ext.wake
			if r.Ver != q.Ver || len(r.Cmds) > 0 {
				c.ext.queue = nil
				c.mu.Unlock()
				return r, nil
			}
			c.mu.Unlock()
			select {
			case <-wake:
			case <-stop:
				return r, nil
			}
		}
	})
	handle("/status", func(b []byte) (any, error) { // активный домен и остаток вкладок
		var q struct {
			Left int    `json:"left"`
			Host string `json:"host"`
		}
		err := json.Unmarshal(b, &q)
		c.mu.Lock()
		c.ext.left, c.ext.host = q.Left, clip(q.Host, 253)
		c.mu.Unlock()
		return struct{}{}, err
	})
	handle("/decide", func(b []byte) (any, error) { // адреса не сохраняются
		var urls []string
		if err := json.Unmarshal(b, &urls); err != nil {
			return nil, err
		}
		c.mu.Lock()
		rs := c.pol.webRules(nowMs())
		c.mu.Unlock()
		out := make([]*WebRule, len(urls))
		for i, u := range urls {
			out[i] = decide(rs, u)
		}
		return out, nil
	})
	handle("/ask", func(b []byte) (any, error) {
		var host string
		if err := json.Unmarshal(b, &host); err != nil || !hostRe.MatchString(strings.ToLower(host)) {
			return nil, http.ErrNotSupported
		}
		c.mu.Lock()
		if !slices.Contains(c.asks, host) && len(c.asks) < 5 {
			c.asks = append(c.asks, clip(host, 253))
		}
		c.mu.Unlock()
		return struct{}{}, nil
	})
	handle("/result", func(b []byte) (any, error) {
		var a Ack
		if err := json.Unmarshal(b, &a); err != nil {
			return nil, err
		}
		c.mu.Lock()
		if ch := c.acks[a.ID]; ch != nil {
			ch <- a
			delete(c.acks, a.ID)
		}
		c.mu.Unlock()
		return struct{}{}, nil
	})
	return mux
}

func clip(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}
	return s
}
