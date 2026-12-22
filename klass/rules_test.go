package main

import "testing"

func site(id, eff, scope, match, target string, until int64) Rule {
	return Rule{ID: id, Kind: "site", Effect: eff, Scope: scope, Match: match, Target: target, Until: until}
}

func TestSiteMatching(t *testing.T) {
	for _, c := range []struct {
		match, target, url string
		want               bool
	}{
		{"domain", "example.org", "https://example.org/", true},
		{"domain", "example.org", "https://www.example.org/a?b", true},
		{"domain", "example.org", "http://example.org:8080", true},
		{"domain", "example.org", "https://example.org./x", true},
		{"domain", "example.org", "https://u:p@example.org/x", true},
		{"domain", "example.org", "https://otherexample.org/", false},
		{"domain", "example.org", "https://example.org.evil.com/", false},
		{"domain", "example.org", "https://a.com/?u=https://example.org/", false},
		{"host", "example.org", "https://www.example.org/", false},
		{"host", "example.org", "https://example.org/", true},
		{"path", "example.org/games", "https://example.org/games/1", true},
		{"path", "example.org/games", "https://example.org/gamesroom", false},
		{"domain", "xn--e1afmkfd.xn--p1ai", "https://xn--e1afmkfd.xn--p1ai/", true},
	} {
		p := Policy{Lesson: &Lesson{Ends: 100}, Rules: []Rule{site("r", "block", "seat", c.match, c.target, 0)}}
		if got := decide(p.webRules(1), c.url) != nil; got != c.want {
			t.Errorf("%s %s против %s: %v", c.match, c.target, c.url, got)
		}
	}
	for _, bad := range []string{"", "a b", "-a.com", "a..b", "x.com?q", "пример.рф"} {
		if _, err := siteRegex("domain", bad); err == nil {
			t.Errorf("принят неверный адрес %q", bad)
		}
	}
}

func TestPriorities(t *testing.T) {
	u := "https://example.org/"
	base := site("base", "block", "base", "domain", "example.org", 0)
	lesson := site("l", "block", "lesson", "domain", "example.org", 0)
	seatAllow := site("sa", "allow", "seat", "domain", "example.org", 0)
	seatBlock := site("sb", "block", "seat", "domain", "example.org", 0)
	exc := Rule{ID: "e", Kind: "site", Effect: "except", Scope: "seat", Target: "sb", Until: 50}
	excBase := Rule{ID: "eb", Kind: "site", Effect: "except", Scope: "seat", Target: "base", Until: 50}
	for name, c := range map[string]struct {
		rules  []Rule
		strict bool
		now    int64
		want   string
	}{
		"личное разрешение сильнее урока":    {[]Rule{lesson, seatAllow}, false, 1, ""},
		"при равенстве запрет":               {[]Rule{seatAllow, seatBlock}, false, 1, "sb"},
		"исключение действует":               {[]Rule{seatBlock, exc}, false, 1, ""},
		"исключение снимает одно правило":    {[]Rule{lesson, seatBlock, exc}, false, 1, "l"},
		"исключение истекло":                 {[]Rule{seatBlock, exc}, false, 50, "sb"},
		"базовый запрет сильнее всего (T11)": {[]Rule{base, seatAllow, excBase}, false, 1, "base"},
		"базовый запрет и вне урока":         {[]Rule{base}, false, 200, "base"},
		"строгий режим":                      {nil, true, 1, "strict"},
		"строгий режим, сайт разрешён":       {[]Rule{site("a", "allow", "lesson", "domain", "example.org", 0)}, true, 1, ""},
		"урок закончился":                    {[]Rule{lesson}, true, 100, ""},
	} {
		p := Policy{Lesson: &Lesson{Ends: 100, Strict: c.strict}, Rules: c.rules}
		got := ""
		if d := decide(p.webRules(c.now), u); d != nil {
			got = d.Rule
		}
		if got != c.want {
			t.Errorf("%s: получили %q, ждали %q", name, got, c.want)
		}
	}
}

func TestLocalize(t *testing.T) { // часы ученика отстают на 1000
	p := Policy{Now: 5000, Lesson: &Lesson{Ends: 6000}, Rules: []Rule{{Until: 5500}, {}}}.localize(4000)
	if p.Lesson.Ends != 5000 || p.Rules[0].Until != 4500 || p.Rules[1].Until != 0 {
		t.Fatal(p, p.Lesson)
	}
}
