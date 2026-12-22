package main

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Rule — одно правило доступа. Until: Unix мс, 0 — до конца урока.
type Rule struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`   // site | app
	Effect string `json:"effect"` // block | allow | except (Target = ID снимаемого правила)
	Scope  string `json:"scope"`  // base | seat | group | lesson
	Match  string `json:"match,omitempty"`
	Target string `json:"target"`
	Until  int64  `json:"until"`
	Reason string `json:"reason,omitempty"`
}

type Lesson struct {
	ID      string `json:"id"`
	Profile string `json:"profile"`
	Teacher string `json:"teacher"`
	Ends    int64  `json:"ends"`
	Strict  bool   `json:"strict"` // только разрешённые сайты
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

func siteRegex(match, target string) (string, error) {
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
		if appByID(r.Target) == nil {
			return errors.New("программы нет в каталоге")
		}
		return nil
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
		if r.Until == 0 && p.Lesson != nil {
			r.Until = p.Lesson.Ends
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
		out = append(out, WebRule{r.ID, rulePrio(r), r.Effect == "block", rx, r.Until, r.Reason, r.Scope, regexp.MustCompile(rx)})
	}
	if p.lessonActive(now) && p.Lesson.Strict {
		// Захватываем адрес до конца хоста: он нужен странице отказа.
		rx := `^https?://[^/?#]*`
		out = append(out, WebRule{"strict", 1, true, rx, p.Lesson.Ends, "Открыты только сайты задания", "lesson", regexp.MustCompile(rx)})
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

// blockedApps: id программы → правило, которое её запрещает.
func (p *Policy) blockedApps(now int64) map[string]Rule {
	best := map[string]Rule{}
	for _, r := range p.active(now) {
		if b, ok := best[r.Target]; r.Kind == "app" && (!ok || rulePrio(r) > rulePrio(b)) {
			best[r.Target] = r
		}
	}
	for id, r := range best {
		if r.Effect != "block" {
			delete(best, id)
		}
	}
	return best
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
