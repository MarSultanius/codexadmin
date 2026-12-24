package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"klass/slices"

	"golang.org/x/sys/windows"
)

// App: упакованные приложения узнаём по семейству пакета (в нём издатель),
// классические — по имени файла или OriginalFilename, чтобы не помогло переименование.
type App struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	Family  string   `json:"-"`
	Exe     []string `json:"-"`
	Browser bool     `json:"browser"`
}

var catalog = []App{
	{ID: "calc", Title: "Калькулятор", Family: "Microsoft.WindowsCalculator_8wekyb3d8bbwe", Exe: []string{"win32calc.exe", "calc.exe"}},
	{ID: "notepad", Title: "Блокнот", Family: "Microsoft.WindowsNotepad_8wekyb3d8bbwe", Exe: []string{"notepad.exe"}},
	{ID: "paint", Title: "Paint", Family: "Microsoft.Paint_8wekyb3d8bbwe", Exe: []string{"mspaint.exe"}},
	{ID: "cmd", Title: "Командная строка и PowerShell", Exe: []string{"cmd.exe", "powershell.exe", "pwsh.exe", "windowsterminal.exe"}},
	{ID: "vscode", Title: "Visual Studio Code", Exe: []string{"code.exe"}},
	{ID: "python", Title: "Python и IDLE", Exe: []string{"python.exe", "pythonw.exe"}},
	{ID: "pycharm", Title: "PyCharm", Exe: []string{"pycharm64.exe", "pycharm.exe"}},
	{ID: "scratch", Title: "Scratch", Exe: []string{"scratch 3.exe", "scratch desktop.exe"}},
	{ID: "construct", Title: "Construct 2", Exe: []string{"construct2.exe"}},
	{ID: "unity", Title: "Unity", Exe: []string{"unity.exe", "unity hub.exe"}},
	{ID: "sqlite", Title: "SQLiteStudio", Exe: []string{"sqlitestudio.exe"}},
	{ID: "word", Title: "Word", Exe: []string{"winword.exe"}},
	{ID: "excel", Title: "Excel", Exe: []string{"excel.exe"}},
	{ID: "powerpoint", Title: "PowerPoint", Exe: []string{"powerpnt.exe"}},
	{ID: "solitaire", Title: "Пасьянсы Microsoft", Family: "Microsoft.MicrosoftSolitaireCollection_8wekyb3d8bbwe", Exe: []string{"solitaire.exe", "freecell.exe", "spidersolitaire.exe", "minesweeper.exe"}},
	{ID: "minecraft", Title: "Minecraft", Family: "Microsoft.MinecraftUWP_8wekyb3d8bbwe", Exe: []string{"minecraftlauncher.exe", "minecraft.windows.exe", "tlauncher.exe"}},
	{ID: "roblox", Title: "Roblox", Exe: []string{"robloxplayerbeta.exe", "robloxplayerlauncher.exe"}},
	{ID: "steam", Title: "Steam", Exe: []string{"steam.exe"}},
	{ID: "epic", Title: "Epic Games", Exe: []string{"epicgameslauncher.exe"}},
	{ID: "discord", Title: "Discord", Exe: []string{"discord.exe"}},
	{ID: "telegram", Title: "Telegram", Exe: []string{"telegram.exe"}},
	{ID: "whatsapp", Title: "WhatsApp", Family: "5319275A.WhatsAppDesktop_cv1g1gvanyjgm", Exe: []string{"whatsapp.exe"}},
	{ID: "edge", Title: "Microsoft Edge", Exe: []string{"msedge.exe"}, Browser: true},
	{ID: "chrome", Title: "Google Chrome", Exe: []string{"chrome.exe"}, Browser: true},
	{ID: "firefox", Title: "Firefox", Exe: []string{"firefox.exe"}, Browser: true},
	{ID: "yandex", Title: "Яндекс Браузер", Exe: []string{"browser.exe"}, Browser: true},
	{ID: "opera", Title: "Opera", Exe: []string{"opera.exe"}, Browser: true},
	{ID: "brave", Title: "Brave", Exe: []string{"brave.exe"}, Browser: true},
	{ID: "vivaldi", Title: "Vivaldi", Exe: []string{"vivaldi.exe"}, Browser: true},
	{ID: "chromium", Title: "Chromium", Exe: []string{"chromium.exe"}, Browser: true},
	{ID: "tor", Title: "Tor Browser", Exe: []string{"tor.exe"}, Browser: true},
	{ID: "ie", Title: "Internet Explorer", Exe: []string{"iexplore.exe"}, Browser: true},
}

func appByID(id string) *App {
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i]
		}
	}
	return nil
}

// Программа вне каталога задаётся как exe:имя.exe. Системные и собственные процессы запретить нельзя.
var exeRe = regexp.MustCompile(`^exe:[^\\/:*?"<>|]{1,100}\.exe$`)
var protected = []string{"explorer.exe", "dwm.exe", "winlogon.exe", "csrss.exe", "lsass.exe", "services.exe", "svchost.exe", "wininit.exe", "sihost.exe", "taskmgr.exe",
	"taskhostw.exe", "ctfmon.exe", "conhost.exe", "applicationframehost.exe", "startmenuexperiencehost.exe", "searchhost.exe", "shellexperiencehost.exe", "logonui.exe",
	"securityhealthsystray.exe", "msmpeng.exe", "osk.exe", "magnify.exe", "narrator.exe", "klassstudent.exe", "klassteacher.exe", "klass.exe"}

func validApp(target string) error {
	if appByID(target) != nil {
		return nil
	}
	if !exeRe.MatchString(target) || target != strings.ToLower(target) {
		return errors.New("неверное имя программы")
	}
	if slices.Contains(protected, target[4:]) {
		return errors.New("это системная программа, её запрещать нельзя")
	}
	return nil
}

func appTitle(target string) string {
	if a := appByID(target); a != nil {
		return a.Title
	}
	return strings.TrimPrefix(target, "exe:")
}

var onlyPrefix string // только для проверок

type proc struct {
	app    string // из каталога, "" — вне его
	names  []string
	path   string
	family string
	title  string
	parent uint32
	born   time.Time
	asked  time.Time // когда в последний раз просили закрыть
	warned time.Time // когда попросили впервые
}

func (p *proc) is(target string) bool {
	return p.app == target || (strings.HasPrefix(target, "exe:") && slices.Contains(p.names, target[4:]))
}

func (p *proc) key() string {
	if p.app != "" || len(p.names) == 0 {
		return p.app
	}
	return "exe:" + p.names[0]
}

// system: компоненты Windows, средства доступности и сама программа. Калькулятор и другое из каталога сюда не входит.
func (p *proc) system() bool {
	if p.app != "" {
		return false
	}
	if p.path == "" { // чужой процесс, к которому нет доступа
		return true
	}
	win := strings.ToLower(os.Getenv("SystemRoot")) + `\`
	return strings.HasPrefix(p.path, win) || slices.Contains(protected, p.names[0])
}

type appWatch struct {
	mu      sync.Mutex
	session uint32
	procs   map[uint32]*proc // все процессы сеанса
	files   map[string]bool  // запускавшиеся браузеры, для брандмауэра
}

func newAppWatch() *appWatch {
	w := &appWatch{procs: map[uint32]*proc{}, files: map[string]bool{}}
	windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &w.session)
	return w
}

func (w *appWatch) setSession(s uint32) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s != w.session {
		w.session, w.procs = s, map[uint32]*proc{}
	}
}

func (w *appWatch) scan() error {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	w.mu.Lock()
	defer w.mu.Unlock()
	live := map[uint32]bool{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(h, &e); err == nil; err = windows.Process32Next(h, &e) {
		pid := e.ProcessID
		var s uint32
		if windows.ProcessIdToSessionId(pid, &s) != nil || s != w.session {
			continue
		}
		live[pid] = true
		if w.procs[pid] == nil {
			p := identify(pid, windows.UTF16ToString(e.ExeFile[:]))
			p.parent = e.ParentProcessID
			w.procs[pid] = p
			if a := appByID(p.app); a != nil && a.Browser && p.path != "" {
				w.files[p.path] = true
			}
		}
	}
	for pid := range w.procs {
		if !live[pid] {
			delete(w.procs, pid)
		}
	}
	return nil
}

func (w *appWatch) browserFiles() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []string{}
	for f := range w.files {
		out = append(out, f)
	}
	return out
}

func (w *appWatch) running() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]bool{}
	for _, p := range w.procs {
		out[p.key()] = true
	}
	return out
}

func (w *appWatch) pids(target string) []uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []uint32
	for pid, p := range w.procs {
		if p.is(target) {
			out = append(out, pid)
		}
	}
	return out
}

type AppView struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Active bool   `json:"active"`
	Min    bool   `json:"min"`
}

// list — программы с окнами. Заголовки окон не передаются: в них бывают имена и переписка.
func (w *appWatch) list(wins []WinInfo) []AppView {
	w.mu.Lock()
	defer w.mu.Unlock()
	out, at := []AppView{}, map[string]int{}
	for _, v := range wins {
		p := w.procs[v.Pid]
		if p == nil || p.system() || p.key() == "" {
			continue
		}
		k := p.key()
		i, ok := at[k]
		if !ok {
			t := appTitle(k)
			if p.app == "" && p.title != "" {
				t = p.title
			}
			i = len(out)
			at[k] = i
			out = append(out, AppView{Key: k, Title: t, Min: true})
		}
		out[i].Active = out[i].Active || v.Active
		out[i].Min = out[i].Min && v.Min
	}
	return out
}

var getPackageFamilyName = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")

func identify(pid uint32, exe string) *proc {
	p := &proc{born: time.Now(), names: []string{strings.ToLower(exe)}}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return p
	}
	defer windows.CloseHandle(h)
	var c, x, k, u windows.Filetime
	if windows.GetProcessTimes(h, &c, &x, &k, &u) == nil {
		p.born = time.Unix(0, c.Nanoseconds())
	}
	buf := make([]uint16, 256)
	n := uint32(len(buf))
	if getPackageFamilyName.Find() == nil { // нет в Windows 7
		if r, _, _ := getPackageFamilyName.Call(uintptr(h), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); r == 0 {
			p.family = windows.UTF16ToString(buf)
		}
	}
	path := make([]uint16, 1024)
	n = uint32(len(path))
	if windows.QueryFullProcessImageName(h, 0, &path[0], &n) == nil {
		f := windows.UTF16ToString(path)
		p.path = strings.ToLower(f)
		o, t := versionInfo(f)
		p.title = t
		if o = strings.TrimSuffix(strings.ToLower(o), ".mui"); o != "" && o != p.names[0] {
			p.names = append(p.names, o)
		}
	}
	for _, a := range catalog {
		if a.Family != "" && strings.EqualFold(a.Family, p.family) {
			p.app = a.ID
			return p
		}
	}
	for _, a := range catalog {
		for _, e := range a.Exe {
			if slices.Contains(p.names, e) {
				p.app = a.ID
				return p
			}
		}
	}
	return p
}

func versionInfo(path string) (original, title string) {
	n, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || n == 0 {
		return
	}
	b := make([]byte, n)
	if windows.GetFileVersionInfo(path, 0, n, unsafe.Pointer(&b[0])) != nil {
		return
	}
	var tr *[2]uint16
	var l uint32
	if windows.VerQueryValue(unsafe.Pointer(&b[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&tr), &l) != nil || l < 4 {
		return
	}
	hex4 := func(v uint16) string { s := "000" + strconv.FormatUint(uint64(v), 16); return s[len(s)-4:] }
	get := func(name string) string {
		var s *uint16
		if windows.VerQueryValue(unsafe.Pointer(&b[0]), `\StringFileInfo\`+hex4(tr[0])+hex4(tr[1])+`\`+name, unsafe.Pointer(&s), &l) != nil || l == 0 {
			return ""
		}
		return strings.TrimSpace(windows.UTF16PtrToString(s))
	}
	if o := get("OriginalFilename"); o != "" {
		original = filepath.Base(o)
	}
	return original, clip(get("FileDescription"), 80)
}

func kill(pid uint32) error {
	h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.TerminateProcess(h, 1)
}

// watchApps: запущенное после запрета останавливаем сразу (данных в нём ещё нет),
// открытое раньше — только просим закрыться.
// shortcut: окно запрещённой программы может мелькнуть до 0,3 с (на контрольной до 0,1 с); заменить на AppLocker, если его смена без выхода из сеанса подтвердится на ноутбуках класса.
func (c *Client) watchApps() {
	if err := c.apps.scan(); err != nil {
		log.Println("процессы:", err)
		return
	}
	c.mu.Lock()
	rules := []Rule{}
	for _, r := range c.pol.active(nowMs()) {
		if r.Kind == "app" {
			rules = append(rules, r)
		}
	}
	l := c.pol.Lesson
	only := l != nil && l.AppsOnly
	if !only && len(rules) == 0 {
		c.since = map[string]time.Time{}
		c.mu.Unlock()
		return
	}
	now, live := time.Now(), map[string]bool{}
	since := func(id string) time.Time { // когда запрет вступил в силу
		live[id] = true
		if c.since[id].IsZero() {
			c.since[id] = now
		}
		return c.since[id]
	}
	for _, r := range rules {
		since(r.ID)
	}
	if only {
		since("only")
	}
	for id := range c.since {
		if !live[id] {
			delete(c.since, id)
		}
	}
	start := map[string]time.Time{}
	for k, v := range c.since {
		start[k] = v
	}
	wins := map[uint32]bool{}
	for _, w := range c.ainfo.Wins {
		wins[w.Pid] = true
	}
	a := c.agent
	c.mu.Unlock()

	ask, still, over := map[string][]uint32{}, map[string]bool{}, map[string]bool{}
	type hit struct{ key, title, reason string }
	var hits []hit
	c.apps.mu.Lock()
	for pid, p := range c.apps.procs {
		ban := banOf(rules, p)
		at := time.Time{}
		if ban != nil {
			at = start[ban.ID]
		} else if only && wins[pid] && strings.HasPrefix(p.names[0], onlyPrefix) && !p.system() && !allowedApp(rules, p) && !c.apps.childOfAllowed(rules, p) {
			// Фоновые обновления и драйверы окон не имеют, их не трогаем.
			ban, at = &Rule{Reason: "Открыты только разрешённые программы"}, start["only"]
		}
		if ban == nil || slices.Contains(protected, p.names[0]) {
			p.warned = time.Time{}
			continue
		}
		title := appTitle(p.key())
		if p.app == "" && p.title != "" {
			title = p.title
		}
		if p.born.After(at) {
			if err := kill(pid); err != nil {
				log.Println("остановка:", err)
				still[title] = true
				continue
			}
			t := ""
			if ban.Until != 0 {
				t = " до " + time.UnixMilli(ban.Until).Format("15:04")
			}
			hits = append(hits, hit{p.key(), title, t + ". " + ban.Reason})
			continue
		}
		if p.warned.IsZero() {
			p.warned = now
		}
		over[p.key()] = over[p.key()] || now.Sub(p.warned) > 30*time.Second
		if now.Sub(p.asked) > 5*time.Second {
			p.asked = now
			ask[p.key()] = append(ask[p.key()], pid)
		}
		still[title] = true
	}
	c.apps.mu.Unlock()
	c.mu.Lock()
	c.openBanned = []string{}
	for t := range still {
		c.openBanned = append(c.openBanned, t)
	}
	for _, h := range hits {
		c.event("app", h.key, h.title+": запуск запрещён")
	}
	c.mu.Unlock()
	for _, h := range hits {
		if a != nil {
			go a.send(Msg{T: "note", Text: h.title + ": запуск запрещён" + h.reason})
		}
	}
	for k, ps := range ask {
		go c.closePids(ps, over[k])
	}
}

// childOfAllowed: программа, которую ученик запустил из разрешённой среды, например свою игру из VS Code. Под w.mu.
func (w *appWatch) childOfAllowed(rules []Rule, p *proc) bool {
	for i := 0; i < 8; i++ {
		up := w.procs[p.parent]
		if up == nil || up.born.After(p.born) { // номер процесса занят другим
			return false
		}
		if allowedApp(rules, up) {
			return true
		}
		p = up
	}
	return false
}

// closeApp: приказ преподавателя. Сначала обычная просьба закрыться, потом принудительно.
func (c *Client) closeApp(target string) Ack {
	if err := validApp(target); err != nil {
		return Ack{Status: stRejected, Reason: err.Error()}
	}
	pids := c.apps.pids(target)
	if len(pids) == 0 {
		return Ack{Status: stApplied, Reason: "программа не запущена"}
	}
	return c.closePids(pids, true)
}

func (c *Client) closePids(pids []uint32, force bool) Ack {
	var s []string
	for _, p := range pids {
		s = append(s, strconv.Itoa(int(p)))
	}
	cid := randHex(6)
	r := c.askAgent(Msg{T: "cmd", Cmd: &Cmd{ID: cid, Type: "closePids", Args: map[string]string{"pids": strings.Join(s, ",")}}}, cid, 6*time.Second)
	if force && r.Status == stPartial { // вопрос «сохранить?» не должен отменять приказ преподавателя
		r = Ack{Status: stApplied, Reason: "закрыта принудительно"}
		c.apps.mu.Lock()
		for _, pid := range pids {
			if p := c.apps.procs[pid]; p != nil && !slices.Contains(protected, p.names[0]) {
				if err := kill(pid); err != nil {
					r = Ack{Status: stPartial, Reason: "программа не закрылась: " + err.Error()}
				}
			}
		}
		c.apps.mu.Unlock()
	}
	if r.Status == stApplied {
		// Окон больше нет, но Windows держит упакованное приложение в фоне.
		c.apps.mu.Lock()
		for _, pid := range pids {
			if p := c.apps.procs[pid]; p != nil && p.family != "" {
				kill(pid)
			}
		}
		c.apps.mu.Unlock()
	}
	return r
}
