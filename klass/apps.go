package main

import (
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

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
	{ID: "calc", Title: "Калькулятор", Family: "Microsoft.WindowsCalculator_8wekyb3d8bbwe", Exe: []string{"win32calc.exe"}},
	{ID: "solitaire", Title: "Пасьянсы Microsoft", Family: "Microsoft.MicrosoftSolitaireCollection_8wekyb3d8bbwe"},
	{ID: "minecraft", Title: "Minecraft для Windows", Family: "Microsoft.MinecraftUWP_8wekyb3d8bbwe", Exe: []string{"minecraftlauncher.exe"}},
	{ID: "roblox", Title: "Roblox", Exe: []string{"robloxplayerbeta.exe"}},
	{ID: "steam", Title: "Steam", Exe: []string{"steam.exe"}},
	{ID: "discord", Title: "Discord", Exe: []string{"discord.exe"}},
	{ID: "telegram", Title: "Telegram", Exe: []string{"telegram.exe"}},
	{ID: "chrome", Title: "Google Chrome", Exe: []string{"chrome.exe"}, Browser: true},
	{ID: "firefox", Title: "Firefox", Exe: []string{"firefox.exe"}, Browser: true},
	{ID: "yandex", Title: "Яндекс Браузер", Exe: []string{"browser.exe"}, Browser: true},
	{ID: "opera", Title: "Opera", Exe: []string{"opera.exe"}, Browser: true},
	{ID: "brave", Title: "Brave", Exe: []string{"brave.exe"}, Browser: true},
}

var edgeApp = App{ID: "edge", Title: "Microsoft Edge", Exe: []string{"msedge.exe"}}

func appByID(id string) *App {
	for i := range catalog {
		if catalog[i].ID == id {
			return &catalog[i]
		}
	}
	return nil
}

type proc struct {
	app   string
	born  time.Time
	asked time.Time // когда в последний раз просили закрыть
}

type appWatch struct {
	mu      sync.Mutex
	session uint32
	procs   map[uint32]*proc // все процессы сеанса; app == "" — вне каталога
}

func newAppWatch() *appWatch {
	w := &appWatch{procs: map[uint32]*proc{}}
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
			w.procs[pid] = identify(pid, windows.UTF16ToString(e.ExeFile[:]))
		}
	}
	for pid := range w.procs {
		if !live[pid] {
			delete(w.procs, pid)
		}
	}
	return nil
}

func (w *appWatch) running() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]bool{}
	for _, p := range w.procs {
		if p.app != "" {
			out[p.app] = true
		}
	}
	return out
}

func (w *appWatch) pids(app string) []uint32 {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []uint32
	for pid, p := range w.procs {
		if p.app == app {
			out = append(out, pid)
		}
	}
	return out
}

var getPackageFamilyName = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetPackageFamilyName")

func identify(pid uint32, exe string) *proc {
	p := &proc{born: time.Now()}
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
	family := ""
	if r, _, _ := getPackageFamilyName.Call(uintptr(h), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); r == 0 {
		family = windows.UTF16ToString(buf)
	}
	names := []string{strings.ToLower(exe)}
	path := make([]uint16, 1024)
	n = uint32(len(path))
	if windows.QueryFullProcessImageName(h, 0, &path[0], &n) == nil {
		if o := originalName(windows.UTF16ToString(path)); o != "" {
			names = append(names, strings.ToLower(o))
		}
	}
	for _, a := range append([]App{edgeApp}, catalog...) {
		if a.Family != "" && strings.EqualFold(a.Family, family) {
			p.app = a.ID
			return p
		}
		for _, e := range a.Exe {
			for _, n := range names {
				if e == n {
					p.app = a.ID
					return p
				}
			}
		}
	}
	return p
}

func originalName(path string) string {
	n, err := windows.GetFileVersionInfoSize(path, nil)
	if err != nil || n == 0 {
		return ""
	}
	b := make([]byte, n)
	if windows.GetFileVersionInfo(path, 0, n, unsafe.Pointer(&b[0])) != nil {
		return ""
	}
	var tr *[2]uint16
	var l uint32
	if windows.VerQueryValue(unsafe.Pointer(&b[0]), `\VarFileInfo\Translation`, unsafe.Pointer(&tr), &l) != nil || l < 4 {
		return ""
	}
	hex4 := func(v uint16) string { s := "000" + strconv.FormatUint(uint64(v), 16); return s[len(s)-4:] }
	var s *uint16
	if windows.VerQueryValue(unsafe.Pointer(&b[0]), `\StringFileInfo\`+hex4(tr[0])+hex4(tr[1])+`\OriginalFilename`, unsafe.Pointer(&s), &l) != nil || l == 0 {
		return ""
	}
	return filepath.Base(windows.UTF16PtrToString(s))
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
// shortcut: окно запрещённой программы может мелькнуть до 0,3 с; заменить на AppLocker, если его смена без выхода из сеанса подтвердится на пилотных машинах.
func (c *Client) watchApps() {
	if err := c.apps.scan(); err != nil {
		log.Println("процессы:", err)
		return
	}
	c.mu.Lock()
	bans := c.pol.blockedApps(nowMs())
	if c.cfg.BlockBrowsers && c.hasSiteRules() {
		for _, a := range catalog {
			if _, ok := bans[a.ID]; a.Browser && !ok {
				bans[a.ID] = Rule{Reason: "На этом уроке открыт только Edge"}
			}
		}
	}
	for id := range c.since {
		if _, ok := bans[id]; !ok {
			delete(c.since, id)
		}
	}
	now := time.Now()
	for id := range bans {
		if c.since[id].IsZero() {
			c.since[id] = now
		}
	}
	since := map[string]time.Time{}
	for k, v := range c.since {
		since[k] = v
	}
	a := c.agent
	c.mu.Unlock()
	if len(bans) == 0 {
		return
	}
	ask := map[string][]string{}
	c.apps.mu.Lock()
	for pid, p := range c.apps.procs {
		r, banned := bans[p.app]
		if p.app == "" || !banned {
			continue
		}
		if p.born.After(since[p.app]) {
			if err := kill(pid); err != nil {
				log.Println("остановка:", p.app, err)
			} else if a != nil {
				t := appByID(p.app).Title + ": запуск запрещён"
				if r.Until != 0 {
					t += " до " + time.UnixMilli(r.Until).Format("15:04")
				}
				if r.Reason != "" {
					t += ". " + r.Reason
				}
				go a.send(Msg{T: "note", Text: t})
			}
		} else if now.Sub(p.asked) > 5*time.Second {
			p.asked = now
			ask[p.app] = append(ask[p.app], strconv.Itoa(int(pid)))
		}
	}
	c.apps.mu.Unlock()
	for id := range ask {
		go c.closeApp(id)
	}
}

// closeApp штатно просит программу закрыться и проверяет, что вышло.
func (c *Client) closeApp(id string) Ack {
	app := appByID(id)
	if app == nil {
		return Ack{Status: stRejected, Reason: "программы нет в каталоге"}
	}
	pids := c.apps.pids(id)
	if len(pids) == 0 {
		return Ack{Status: stApplied, Reason: "программа не запущена"}
	}
	var s []string
	for _, p := range pids {
		s = append(s, strconv.Itoa(int(p)))
	}
	cid := randHex(6)
	r := c.askAgent(Msg{T: "cmd", Cmd: &Cmd{ID: cid, Type: "closePids", Args: map[string]string{"pids": strings.Join(s, ",")}}}, cid, 6*time.Second)
	if r.Status == stApplied && app.Family != "" {
		// Окон больше нет, но Windows держит упакованное приложение в фоне.
		for _, p := range pids {
			kill(p)
		}
	}
	return r
}
