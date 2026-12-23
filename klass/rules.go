package main

import (
	"errors"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Rule — одно правило доступа. Until: Unix мс, 0 — пока преподаватель не отменит.
type Rule struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`   // site | app
	Effect string `json:"effect"` // block | allow | except (Target = ID снимаемого правила)
	Scope  string `json:"scope"`  // base | seat | group | lesson
	Match  string `json:"match,omitempty"`
	Target string `json:"target"`
	Until  int64  `json:"until"`
	Reason string `json:"reason,omitempty"`
	Cat    string `json:"cat,omitempty"` // категория или сценарий, из которого создано правило
}

// Lesson — открытый класс: он идёт постоянно, время урока преподаватель не задаёт.
type Lesson struct {
	ID       string `json:"id"`
	Profile  string `json:"profile"`
	Teacher  string `json:"teacher"`
	Ends     int64  `json:"ends"`
	Strict   bool   `json:"strict"`   // только разрешённые сайты
	NetOff   bool   `json:"netoff"`   // внешний интернет закрыт полностью
	AppsOnly bool   `json:"appsonly"` // только разрешённые программы
	NoClip   bool   `json:"noclip"`   // буфер обмена очищается
	NoUSB    bool   `json:"nousb"`    // флешки закрыты
	NoDown   bool   `json:"nodown"`   // загрузка файлов из браузера закрыта
	NoExt    bool   `json:"noext"`    // расширения браузера закрыты
	MaxTabs  int    `json:"maxtabs"`  // 0 — без ограничения
}

// Policy — полный снимок правил одного места. Передаётся целиком, поэтому
// после обрыва связи не нужно воспроизводить старые команды.
type Policy struct {
	Ver    int64   `json:"ver"`
	Now    int64   `json:"now"` // часы отправителя
	Lesson *Lesson `json:"lesson,omitempty"`
	Rules  []Rule  `json:"rules"`
}

// WebRule — готовое правило для расширения. Go и declarativeNetRequest
// используют один движок (RE2) и одни приоритеты, поэтому решают одинаково.
type WebRule struct {
	Rule   string `json:"rule"`
	Prio   int    `json:"prio"`
	Block  bool   `json:"block"`
	Regex  string `json:"regex"`
	Until  int64  `json:"until"`
	Reason string `json:"reason"`
	Scope  string `json:"scope"`
	re     *regexp.Regexp
}

var scopePrio = map[string]int{"lesson": 1, "group": 2, "seat": 3, "base": 5}
var hostRe = regexp.MustCompile(`^([a-z0-9_]([a-z0-9_-]*[a-z0-9_])?\.)*[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?$`)

var wordRe = regexp.MustCompile(`^[a-z0-9-]{4,30}$`)

func siteRegex(match, target string) (string, error) {
	if match == "word" { // часть имени сайта, в списках пишется *слово*
		if !wordRe.MatchString(target) {
			return "", errors.New("слово в адресе: от 4 латинских букв и цифр")
		}
		return `^https?://([^/?#]*@)?[^/?#@]*` + target + `[^/?#@]*([/?#]|$)`, nil
	}
	host, path, hasPath := strings.Cut(target, "/")
	if len(host) > 253 || !hostRe.MatchString(host) {
		return "", errors.New("неверный адрес сайта")
	}
	h := regexp.QuoteMeta(host) + `\.?(:\d+)?`
	switch match {
	case "host":
		return `^https?://([^/?#]*@)?` + h + `([/?#]|$)`, nil
	case "domain":
		return `^https?://([^/?#]*[.@])?` + h + `([/?#]|$)`, nil
	case "url": // одна страница вместе с параметрами, например ролик по ссылке watch?v=…
		if !hasPath || path == "" || strings.ContainsAny(path, "# ") || len(path) > 300 {
			return "", errors.New("нужен адрес страницы")
		}
		return `^https?://([^/?#]*@)?` + h + `/` + regexp.QuoteMeta(path) + `([&#]|$)`, nil
	case "path":
		path = strings.TrimRight(path, "/")
		if !hasPath || path == "" || strings.ContainsAny(path, "?# ") || len(path) > 300 {
			return "", errors.New("неверный путь")
		}
		return `^https?://([^/?#]*@)?` + h + `/` + regexp.QuoteMeta(path) + `([/?#]|$)`, nil
	}
	return "", errors.New("неизвестная область правила")
}

func validateRule(r Rule) error {
	if scopePrio[r.Scope] == 0 {
		return errors.New("неизвестный уровень правила")
	}
	if r.Effect == "except" {
		if r.Target == "" {
			return errors.New("не указано правило")
		}
		return nil
	}
	if r.Effect != "block" && r.Effect != "allow" {
		return errors.New("неизвестное действие")
	}
	switch r.Kind {
	case "site":
		_, err := siteRegex(r.Match, r.Target)
		return err
	case "app":
		return validApp(r.Target)
	}
	return errors.New("неизвестный тип правила")
}

func (p *Policy) lessonActive(now int64) bool { return p.Lesson != nil && now < p.Lesson.Ends }

// active возвращает действующие правила с учётом сроков и исключений.
// Базовые правила организации исключением не снимаются.
func (p *Policy) active(now int64) []Rule {
	live := func(r Rule) bool {
		return r.Scope == "base" || (p.lessonActive(now) && (r.Until == 0 || now < r.Until))
	}
	off := map[string]bool{}
	for _, r := range p.Rules {
		if r.Effect == "except" && live(r) {
			off[r.Target] = true
		}
	}
	var out []Rule
	for _, r := range p.Rules {
		if r.Effect == "except" || !live(r) || (off[r.ID] && r.Scope != "base") {
			continue
		}
		out = append(out, r)
	}
	return out
}

func rulePrio(r Rule) int { // при равном уровне запрет сильнее разрешения
	n := scopePrio[r.Scope]*2 + 1
	if r.Effect == "block" {
		n++
	}
	if r.Match == "word" { // слово захватывает и лишнее, поэтому разрешённый сайт сильнее
		n = scopePrio[r.Scope] * 2
	}
	return n
}

func (p *Policy) webRules(now int64) []WebRule {
	out := []WebRule{}
	for _, r := range p.active(now) {
		if r.Kind != "site" {
			continue
		}
		rx, err := siteRegex(r.Match, r.Target)
		if err != nil {
			continue
		}
		out = append(out, WebRule{r.ID, rulePrio(r), r.Effect == "block", rx, r.Until, r.Reason, r.Scope, compiled(rx)})
	}
	if p.lessonActive(now) && (p.Lesson.Strict || p.Lesson.NetOff) {
		// Захватываем адрес до конца хоста: он нужен странице отказа.
		rx := `^https?://[^/?#]*`
		w := WebRule{"strict", 1, true, rx, 0, "Открыты только сайты задания", "lesson", compiled(rx)}
		if p.Lesson.NetOff {
			w.Prio, w.Reason = 99, "Интернет сейчас закрыт"
		}
		out = append(out, w)
	}
	return out
}

func decide(rules []WebRule, url string) *WebRule {
	var best *WebRule
	for i := range rules {
		if (best == nil || rules[i].Prio > best.Prio) && rules[i].re.MatchString(url) {
			best = &rules[i]
		}
	}
	if best != nil && best.Block {
		return best
	}
	return nil
}

var rxCache sync.Map

func compiled(rx string) *regexp.Regexp {
	if v, ok := rxCache.Load(rx); ok {
		return v.(*regexp.Regexp)
	}
	re := regexp.MustCompile(rx)
	rxCache.Store(rx, re)
	return re
}

// decideHost — решение сетевого фильтра: внутри HTTPS виден только узел, не страница.
// Если на узле разрешена отдельная страница и работает расширение, узел открываем, а страницы разбирает оно.
func decideHost(rules []WebRule, raw []Rule, host string, ext bool) *WebRule {
	b := decide(rules, "https://"+host+"/")
	if b == nil || !ext || b.Scope == "base" || b.Prio == 99 {
		return b
	}
	for _, r := range raw {
		if r.Kind == "site" && r.Effect == "allow" && (r.Match == "path" || r.Match == "url") && rulePrio(r) > b.Prio {
			h, _, _ := strings.Cut(r.Target, "/")
			if h == host || "www."+h == host || h == "www."+host {
				return nil
			}
		}
	}
	return b
}

// appBan возвращает правило, которое запрещает программу, или nil.
func (p *Policy) appBan(now int64, a *proc) *Rule { return banOf(p.active(now), a) }

func banOf(rules []Rule, a *proc) *Rule {
	var best *Rule
	for i := range rules {
		r := &rules[i]
		if r.Kind == "app" && a.is(r.Target) && (best == nil || rulePrio(*r) > rulePrio(*best)) {
			best = r
		}
	}
	if best != nil && best.Effect == "block" {
		return best
	}
	return nil
}

func allowedApp(rules []Rule, a *proc) bool {
	for _, r := range rules {
		if r.Kind == "app" && r.Effect == "allow" && a.is(r.Target) {
			return true
		}
	}
	return false
}

// localize переводит сроки с часов преподавателя на местные.
func (p Policy) localize(now int64) Policy {
	d := now - p.Now
	p.Now = now
	if p.Lesson != nil {
		l := *p.Lesson
		l.Ends += d
		p.Lesson = &l
	}
	rs := make([]Rule, len(p.Rules))
	for i, r := range p.Rules {
		if r.Until != 0 {
			r.Until += d
		}
		rs[i] = r
	}
	p.Rules = rs
	return p
}

func nowMs() int64 { return time.Now().UnixMilli() }
