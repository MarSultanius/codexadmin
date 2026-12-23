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

	"klass/slices"
)

// Template — общие правила класса, действуют постоянно.
type Template struct {
	Name     string   `json:"name"`
	Strict   bool     `json:"strict"`
	NetOff   bool     `json:"netoff"`
	AppsOnly bool     `json:"appsonly"`
	NoClip   bool     `json:"noclip"`
	NoUSB    bool     `json:"nousb"`
	NoDown   bool     `json:"nodown"`
	NoExt    bool     `json:"noext"`
	MaxTabs  int      `json:"maxtabs"`
	Allow    []string `json:"allow"` // сайты, открытые в строгом режиме и поверх категорий
	Block    []string `json:"block"`
	Cats     []string `json:"cats"` // запрещённые категории
	Apps     []string `json:"apps"` // запрещённые или, при AppsOnly, единственно разрешённые
}

type Category struct {
	Name  string   `json:"name"`
	Sites []string `json:"sites"`
}

type Config struct {
	Templates []Template `json:"templates"` // ровно один, classRules
	Cats      []Category `json:"cats"`
	Phrases   []string   `json:"phrases"`
	Order     []int      `json:"order"` // расположение мест на экране
}

const classRules, gamesCat = "Класс", "Игры"

// *слово* закрывает любой сайт с этим словом в имени: перечислить все игровые сайты нельзя.
var gameSites = strings.Fields(`
*games* *igry* *igri* *igrat-* *igrok* *igroutk* *chess* *shahmat* *shakhmat* *shashki* *checkers* *draughts* *solitaire* *sudoku* *tetris* *minesweeper* *roblox* *minecraft* *fortnite* *casino* *unblocked*
poki.com friv.com y8.com kizi.com miniclip.com kongregate.com newgrounds.com itch.io gamejolt.com gamepix.com gameflare.com playhop.com now.gg crazygames.com igroutka.ru
steampowered.com steamcommunity.com epicgames.com battle.net blizzard.com leagueoflegends.com playvalorant.com ea.com supercell.com brawlstars.com worldoftanks.eu tanki.su lesta.ru play.geforcenow.com
lichess.org lidraughts.org playok.com boardgamearena.com flyordie.com gambler.ru cardgames.io solitaired.com solitr.com
agar.io slither.io diep.io krunker.io paper-io.com hole-io.com surviv.io zombsroyale.io shellshock.io skribbl.io gartic.io garticphone.com 1v1.lol narrow.one smashkarts.io ev.io moomoo.io mope.io wings.io littlebigsnake.com
tetr.io jstris.jezevec10.com 2048game.com play2048.co geoguessr.com`)

func defaultConfig() Config {
	return Config{
		Templates: []Template{{Name: classRules, Cats: []string{gamesCat}, Allow: []string{"blockly.games"}}}, // учебные задания Blockly, не игры
		Cats: []Category{
			{"Искусственный интеллект", []string{"chatgpt.com", "openai.com", "gemini.google.com", "aistudio.google.com", "deepseek.com", "claude.ai", "copilot.microsoft.com", "perplexity.ai", "poe.com", "grok.com", "giga.chat", "alice.yandex.ru", "you.com", "character.ai"}},
			{"Решебники", []string{"gdz.ru", "reshak.ru", "megaresheba.ru", "znanija.com", "brainly.com", "photomath.com", "euroki.org", "gdzputina.fun", "otvet.mail.ru"}},
			{"Калькуляторы", []string{"wolframalpha.com", "mathway.com", "symbolab.com", "desmos.com", "geogebra.org", "calculator.net", "calc.ru", "math-solution.ru", "web2.0calc.com", "mathdf.com"}},
			{"Поисковики", []string{"google.com", "google.kz", "google.ru", "bing.com", "yandex.ru", "yandex.kz", "yandex.com", "ya.ru", "duckduckgo.com", "search.yahoo.com", "go.mail.ru"}},
			{"Социальные сети", []string{"instagram.com", "tiktok.com", "vk.com", "vk.ru", "facebook.com", "x.com", "twitter.com", "ok.ru", "threads.net", "pinterest.com", "snapchat.com", "reddit.com"}},
			{"Видео", []string{"youtube.com", "youtu.be", "rutube.ru", "vkvideo.ru", "twitch.tv", "vimeo.com", "dailymotion.com", "dzen.ru"}},
			{gamesCat, gameSites},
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
	if len(s) > 2 && s[0] == '*' && s[len(s)-1] == '*' {
		target = strings.ToLower(s[1 : len(s)-1])
		_, err = siteRegex("word", target)
		return "word", target, err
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
			if err := site(s, "block", n, n+": запрещено"); err != nil {
				return nil, err
			}
		}
	}
	for _, s := range t.Block {
		if err := site(s, "block", t.Name, "Запрещено преподавателем"); err != nil {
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
		e, why := "block", "Запрещено преподавателем"
		if t.AppsOnly {
			e, why = "allow", ""
		}
		out = append(out, TRule{Rule: Rule{Kind: "app", Effect: e, Target: a, Cat: t.Name, Reason: why}, Seats: allSeats()})
	}
	return out, nil
}

func (c *Config) validate() error {
	if len(c.Templates) != 1 || c.Templates[0].Name != classRules { // копия настроек версии 0.3
		c.Templates = defaultConfig().Templates
	}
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
	if len(c.Templates) > 100 || len(c.Cats) > 100 || len(c.Phrases) > 100 {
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
