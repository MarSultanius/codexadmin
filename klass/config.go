package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"time"

	"klass/slices"
)

// Template — сценарий урока. Правка сценария не меняет уже идущий урок.
type Template struct {
	Name      string   `json:"name"`
	Minutes   int      `json:"minutes"`
	Strict    bool     `json:"strict"`
	NetOff    bool     `json:"netoff"`
	AppsOnly  bool     `json:"appsonly"`
	NoClip    bool     `json:"noclip"`
	NoUSB     bool     `json:"nousb"`
	NoDown    bool     `json:"nodown"`
	NoExt     bool     `json:"noext"`
	MaxTabs   int      `json:"maxtabs"`
	Attention bool     `json:"attention"`
	Allow     []string `json:"allow"` // сайты, открытые в строгом режиме и поверх категорий
	Block     []string `json:"block"`
	Cats      []string `json:"cats"` // запрещённые категории
	Apps      []string `json:"apps"` // запрещённые или, при AppsOnly, единственно разрешённые
	Open      []string `json:"open"` // ссылки, которые откроет «Подготовить класс»
	Launch    []string `json:"launch"`
}

type Category struct {
	Name  string   `json:"name"`
	Sites []string `json:"sites"`
}

type Group struct {
	Name     string         `json:"name"`
	Students map[int]string `json:"students"`
	Template string         `json:"template"`
	Days     []int          `json:"days"` // 1 — понедельник
	Time     string         `json:"time"`
}

type Config struct {
	Templates []Template `json:"templates"`
	Cats      []Category `json:"cats"`
	Groups    []Group    `json:"groups"`
	Phrases   []string   `json:"phrases"`
	Active    string     `json:"active"` // выбранная группа
	Absent    []int      `json:"absent"`
	Order     []int      `json:"order"` // расположение мест на экране
}

func defaultConfig() Config {
	hard := []string{"Искусственный интеллект", "Решебники", "Калькуляторы", "Поисковики", "Социальные сети", "Видео", "Игры", "Мессенджеры", "Развлечения", "Переводчики", "Облачные хранилища"}
	fun := []string{"Социальные сети", "Игры", "Развлечения"}
	games := []string{"steam", "roblox", "minecraft", "solitaire", "epic"}
	return Config{
		Templates: []Template{
			{Name: "Свободный урок", Minutes: 45},
			{Name: "Объяснение", Minutes: 15, Attention: true, Cats: fun, Apps: games},
			{Name: "Практика", Minutes: 45, Cats: append([]string{"Мессенджеры", "Видео"}, fun...), Apps: append([]string{"discord", "telegram", "whatsapp"}, games...)},
			{Name: "Программирование", Minutes: 60, Cats: append([]string{"Мессенджеры", "Видео"}, fun...), Apps: append([]string{"discord", "telegram", "whatsapp"}, games...), Launch: []string{"Visual Studio Code"}},
			{Name: "Математика", Minutes: 45, Cats: append([]string{"Калькуляторы", "Решебники", "Искусственный интеллект", "Мессенджеры", "Видео"}, fun...), Apps: append([]string{"calc", "excel"}, games...)},
			{Name: "Контрольная", Minutes: 60, Strict: true, NoUSB: true, NoDown: true, NoExt: true, Cats: hard, Apps: append([]string{"calc", "excel", "cmd", "discord", "telegram", "whatsapp"}, games...)},
			{Name: "Экзамен", Minutes: 60, Strict: true, AppsOnly: true, NoClip: true, NoUSB: true, NoDown: true, NoExt: true, Apps: []string{"edge", "chrome", "firefox", "yandex"}},
			{Name: "Работа в группах", Minutes: 45, Cats: fun, Apps: games},
		},
		Cats: []Category{
			{"Искусственный интеллект", []string{"chatgpt.com", "openai.com", "gemini.google.com", "aistudio.google.com", "deepseek.com", "claude.ai", "copilot.microsoft.com", "perplexity.ai", "poe.com", "grok.com", "giga.chat", "alice.yandex.ru", "you.com", "character.ai"}},
			{"Решебники", []string{"gdz.ru", "reshak.ru", "megaresheba.ru", "znanija.com", "brainly.com", "photomath.com", "euroki.org", "gdzputina.fun", "otvet.mail.ru"}},
			{"Калькуляторы", []string{"wolframalpha.com", "mathway.com", "symbolab.com", "desmos.com", "geogebra.org", "calculator.net", "calc.ru", "math-solution.ru", "web2.0calc.com", "mathdf.com"}},
			{"Поисковики", []string{"google.com", "google.kz", "google.ru", "bing.com", "yandex.ru", "yandex.kz", "yandex.com", "ya.ru", "duckduckgo.com", "search.yahoo.com", "go.mail.ru"}},
			{"Социальные сети", []string{"instagram.com", "tiktok.com", "vk.com", "vk.ru", "facebook.com", "x.com", "twitter.com", "ok.ru", "threads.net", "pinterest.com", "snapchat.com", "reddit.com"}},
			{"Видео", []string{"youtube.com", "youtu.be", "rutube.ru", "vkvideo.ru", "twitch.tv", "vimeo.com", "dailymotion.com", "dzen.ru"}},
			{"Игры", []string{"roblox.com", "poki.com", "crazygames.com", "friv.com", "y8.com", "igroutka.ru", "steampowered.com", "epicgames.com", "miniclip.com", "minecraft.net", "chess.com"}},
			{"Мессенджеры", []string{"web.telegram.org", "telegram.org", "t.me", "web.whatsapp.com", "whatsapp.com", "discord.com", "messenger.com", "viber.com"}},
			{"Развлечения", []string{"netflix.com", "spotify.com", "music.yandex.ru", "music.yandex.kz", "kinopoisk.ru", "ivi.ru", "9gag.com", "pikabu.ru", "soundcloud.com"}},
			{"Облачные хранилища", []string{"drive.google.com", "disk.yandex.ru", "disk.yandex.kz", "dropbox.com", "onedrive.live.com", "cloud.mail.ru", "mega.nz", "icloud.com"}},
			{"Переводчики", []string{"translate.google.com", "translate.yandex.ru", "translate.yandex.kz", "translate.yandex.com", "deepl.com", "reverso.net", "context.reverso.net", "multitran.com"}},
		},
		Phrases: []string{"Вернись к заданию", "Закрой посторонние вкладки", "Подойди к преподавателю", "Проверь третье задание", "Сохрани свою работу", "Осталось пять минут", "Молодец, можешь переходить дальше"},
		Order:   allSeats(),
	}
}

// Без этих узлов многие учебные сайты открываются без оформления и кнопок.
var supportSites = []string{"gstatic.com", "fonts.googleapis.com", "ajax.googleapis.com", "cdnjs.cloudflare.com", "cdn.jsdelivr.net", "unpkg.com"}

func siteTarget(s string) (match, target string, err error) {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://", "http://"} {
		s = strings.TrimPrefix(s, p)
	}
	host, rest, _ := strings.Cut(s, "/")
	host, rest = strings.ToLower(host), strings.TrimRight(rest, "/")
	match, target = "domain", host
	if rest != "" {
		match, target = "path", host+"/"+rest
		if strings.Contains(rest, "?") {
			match = "url"
		}
	}
	_, err = siteRegex(match, target)
	if err != nil {
		err = fmt.Errorf("%s: %w", clip(s, 80), err)
	}
	return
}

func (c *Config) cat(name string) *Category {
	for i := range c.Cats {
		if c.Cats[i].Name == name {
			return &c.Cats[i]
		}
	}
	return nil
}

func (c *Config) template(name string) *Template {
	for i := range c.Templates {
		if c.Templates[i].Name == name {
			return &c.Templates[i]
		}
	}
	return nil
}

func (c *Config) group(name string) *Group {
	for i := range c.Groups {
		if c.Groups[i].Name == name {
			return &c.Groups[i]
		}
	}
	return nil
}

// rules разворачивает сценарий в правила для всего класса.
func (c *Config) rules(t Template) ([]TRule, error) {
	var out []TRule
	site := func(s, effect, cat, reason string) error {
		m, target, err := siteTarget(s)
		if err != nil {
			return err
		}
		out = append(out, TRule{Rule: Rule{Kind: "site", Effect: effect, Match: m, Target: target, Cat: cat, Reason: reason}, Seats: allSeats()})
		return nil
	}
	for _, n := range t.Cats {
		k := c.cat(n)
		if k == nil {
			return nil, fmt.Errorf("нет категории «%s»", n)
		}
		for _, s := range k.Sites {
			m, target, _ := siteTarget(s)
			if allowed := slices.Contains(t.Allow, s) || slices.Contains(t.Allow, target); allowed && m == "domain" {
				continue // сайт задания сильнее категории
			}
			if err := site(s, "block", n, n+": запрещено на уроке"); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range t.Block {
		if err := site(s, "block", t.Name, "Запрещено на уроке"); err != nil {
			return nil, err
		}
	}
	for _, s := range t.Allow {
		if err := site(s, "allow", t.Name, ""); err != nil {
			return nil, err
		}
	}
	if t.Strict {
		for _, s := range supportSites {
			if err := site(s, "allow", "Служебные узлы", ""); err != nil {
				return nil, err
			}
		}
	}
	for _, a := range t.Apps {
		e, why := "block", "Запрещено на уроке"
		if t.AppsOnly {
			e, why = "allow", ""
		}
		out = append(out, TRule{Rule: Rule{Kind: "app", Effect: e, Target: a, Cat: t.Name, Reason: why}, Seats: allSeats()})
	}
	return out, nil
}

func (c *Config) validate() error {
	seen := map[string]bool{}
	name := func(kind, n string) error {
		if n = strings.TrimSpace(n); n == "" || len(n) > 120 {
			return errors.New(kind + ": укажите название")
		}
		if seen[kind+n] {
			return fmt.Errorf("%s «%s» уже есть", kind, n)
		}
		seen[kind+n] = true
		return nil
	}
	if len(c.Templates) > 100 || len(c.Cats) > 100 || len(c.Groups) > 200 || len(c.Phrases) > 100 {
		return errors.New("слишком много записей")
	}
	for _, k := range c.Cats {
		if err := name("Категория", k.Name); err != nil {
			return err
		}
		if len(k.Sites) > 300 {
			return errors.New("в категории больше 300 сайтов")
		}
		for _, s := range k.Sites {
			if _, _, err := siteTarget(s); err != nil {
				return err
			}
		}
	}
	for _, t := range c.Templates {
		if err := name("Сценарий", t.Name); err != nil {
			return err
		}
		if t.Minutes < 1 || t.Minutes > 600 {
			return fmt.Errorf("«%s»: длительность от 1 до 600 минут", t.Name)
		}
		if t.MaxTabs < 0 || t.MaxTabs > 50 {
			return fmt.Errorf("«%s»: вкладок от 1 до 50", t.Name)
		}
		if _, err := c.rules(t); err != nil {
			return fmt.Errorf("«%s»: %w", t.Name, err)
		}
		for _, a := range t.Apps {
			if err := validApp(a); err != nil {
				return fmt.Errorf("«%s»: %w", t.Name, err)
			}
		}
		if t.AppsOnly && len(t.Apps) == 0 {
			return fmt.Errorf("«%s»: выберите хотя бы одну разрешённую программу", t.Name)
		}
		for _, u := range t.Open {
			if !strings.HasPrefix(u, "https://") {
				return fmt.Errorf("«%s»: материалы открываются только по https://", t.Name)
			}
		}
	}
	for _, g := range c.Groups {
		if err := name("Группа", g.Name); err != nil {
			return err
		}
		if g.Template != "" && c.template(g.Template) == nil {
			return fmt.Errorf("«%s»: нет сценария «%s»", g.Name, g.Template)
		}
		if _, err := time.Parse("15:04", g.Time); g.Time != "" && err != nil {
			return fmt.Errorf("«%s»: время в виде 10:00", g.Name)
		}
	}
	if c.Active != "" && c.group(c.Active) == nil {
		c.Active = ""
	}
	o := slices.Clone(c.Order)
	slices.Sort(o)
	if fmt.Sprint(o) != fmt.Sprint(allSeats()) {
		c.Order = allSeats()
	}
	return nil
}

// ---- вход преподавателя ----

type User struct {
	Name  string
	Admin bool
	Salt  []byte
	Hash  []byte
}

// pbkdf2 — PBKDF2-HMAC-SHA256 на один блок (RFC 8018); в стандартной библиотеке Go 1.20 его нет.
func pbkdf2(pass string, salt []byte, iter int) []byte {
	m := hmac.New(sha256.New, []byte(pass))
	m.Write(salt)
	m.Write(binary.BigEndian.AppendUint32(nil, 1))
	u := m.Sum(nil)
	out := append([]byte(nil), u...)
	for i := 1; i < iter; i++ {
		m.Reset()
		m.Write(u)
		u = m.Sum(u[:0])
		for j := range out {
			out[j] ^= u[j]
		}
	}
	return out
}

const passIter = 300000

func (c *Coord) setUser(name, pass string, admin bool) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 80 {
		return errors.New("укажите имя")
	}
	if len([]rune(pass)) < 6 {
		return errors.New("пароль от 6 символов")
	}
	u := User{Name: name, Admin: admin, Salt: make([]byte, 16)}
	if _, err := rand.Read(u.Salt); err != nil {
		return err
	}
	u.Hash = pbkdf2(pass, u.Salt, passIter)
	c.mu.Lock()
	defer c.mu.Unlock()
	us := slices.DeleteFunc(slices.Clone(c.st.Users), func(x User) bool { return strings.EqualFold(x.Name, name) })
	us = append(us, u)
	if err := needAdmin(us); err != nil {
		return err
	}
	c.st.Users = us
	return c.save()
}

func needAdmin(us []User) error {
	for _, u := range us {
		if u.Admin {
			return nil
		}
	}
	return errors.New("нужен хотя бы один администратор")
}

func (c *Coord) dropUser(name string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	us := slices.DeleteFunc(slices.Clone(c.st.Users), func(x User) bool { return strings.EqualFold(x.Name, name) })
	if err := needAdmin(us); err != nil {
		return err
	}
	c.st.Users = us
	return c.save()
}

func (c *Coord) checkUser(name, pass string) *User {
	c.mu.Lock()
	us := c.st.Users
	c.mu.Unlock()
	for _, u := range us {
		if strings.EqualFold(u.Name, strings.TrimSpace(name)) && subtle.ConstantTimeCompare(u.Hash, pbkdf2(pass, u.Salt, passIter)) == 1 {
			u := u
			return &u
		}
	}
	return nil
}
