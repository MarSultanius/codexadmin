package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const svcName = "KlassClient"

func clientDir() string  { return filepath.Join(os.Getenv("ProgramData"), "Klass") }
func programDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "Klass") }

type service struct{}

func (service) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	stop := make(chan struct{})
	c, err := startClient(clientDir(), false, stop)
	if err != nil {
		log.Println(err)
		return true, 1
	}
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for r := range req {
		switch r.Cmd {
		case svc.Interrogate:
			st <- r.CurrentStatus
		case svc.Stop, svc.Shutdown:
			st <- svc.Status{State: svc.StopPending, WaitHint: 8000}
			c.restoreNet()
			close(stop)
			time.Sleep(300 * time.Millisecond)
			return false, 0
		}
	}
	return false, 0
}

// restoreNet возвращает сеть ученика перед остановкой службы.
func (c *Client) restoreNet() {
	c.mu.Lock()
	a := c.agent
	c.cfg.Net = false
	c.mu.Unlock()
	if a != nil {
		a.send(Msg{T: "ui", UI: &AgentUI{}})
		time.Sleep(700 * time.Millisecond)
	}
	c.net.fwMu.Lock()
	defer c.net.fwMu.Unlock()
	if err := fwClear(); err != nil {
		log.Println("брандмауэр:", err)
	}
	if err := restoreLocks(c.dir); err != nil {
		log.Println("политики:", err)
	}
	if err := touchOn(c.dir); err != nil {
		log.Println("сенсорный экран:", err)
	}
}

func startClient(dir string, dev bool, stop chan struct{}) (*Client, error) {
	var cfg ClientCfg
	if err := loadSecret(filepath.Join(dir, "client.dat"), &cfg); err != nil {
		return nil, fmt.Errorf("настройки места: %w", err)
	}
	c := newClient(dir, cfg)
	if cfg.Net { // правила, оставшиеся после внезапного выключения
		if err := touchOn(dir); err != nil {
			log.Println("сенсорный экран:", err)
		}
		go c.keepUpdate(studentExe())
		if err := fwClear(); err != nil {
			log.Println("брандмауэр:", err)
		}
	}
	serve := func(what, addr string, h http.Handler) {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
		for {
			log.Println(what, srv.ListenAndServe())
			time.Sleep(2 * time.Second)
		}
	}
	go serve("мост браузера:", extAddr, c.extHandler())
	go serve("сетевой фильтр:", proxyAddr, c.proxyHandler())
	go c.run(stop)
	go c.superviseAgent(dev, stop)
	return c, nil
}

// superviseAgent держит компонент ровно в сеансе учебной учётной записи.
func (c *Client) superviseAgent(dev bool, stop <-chan struct{}) {
	for {
		var tok windows.Token
		sid := windows.WTSGetActiveConsoleSessionId()
		ok := dev
		if !dev && sid != 0xFFFFFFFF && windows.WTSQueryUserToken(sid, &tok) == nil {
			ok = strings.EqualFold(tokenUser(tok), c.cfg.Student)
		}
		if ok {
			if !dev {
				c.apps.setSession(sid)
				c.mu.Lock()
				c.sid = tokenSID(tok)
				c.mu.Unlock()
			}
			err := c.runAgentProc(tok, stop, func() bool { return dev || windows.WTSGetActiveConsoleSessionId() == sid })
			log.Println("компонент сеанса завершён:", err)
		}
		if tok != 0 {
			tok.Close()
		}
		if !ok {
			c.setAgent(nil, "nologin")
		}
		select {
		case <-stop:
			return
		case <-time.After(time.Second):
		}
	}
}

func (c *Client) runAgentProc(tok windows.Token, stop <-chan struct{}, same func() bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "agent")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if tok != 0 {
		cmd.SysProcAttr.Token = syscall.Token(tok)
		if cmd.Env, err = tok.Environ(false); err != nil {
			return err
		}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	l := &link{r: out, w: in}
	c.setAgent(l, "ok")
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(500 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-stop:
				cmd.Process.Kill()
				return
			case <-t.C:
				if !same() { // смена пользователя: просмотр и ввод прекращаются сразу
					cmd.Process.Kill()
					return
				}
			}
		}
	}()
	for {
		m, jpg, err := l.recv()
		if err != nil {
			break
		}
		if jpg != nil || m.T != "" {
			c.fromAgent(m, jpg)
		}
	}
	close(done)
	c.setAgent(nil, "ok")
	cmd.Process.Kill()
	return cmd.Wait()
}

func tokenSID(t windows.Token) string {
	u, err := t.GetTokenUser()
	if err != nil {
		return ""
	}
	return u.User.Sid.String()
}

func tokenUser(t windows.Token) string {
	u, err := t.GetTokenUser()
	if err != nil {
		return ""
	}
	name, _, _, err := u.User.Sid.LookupAccount("")
	if err != nil {
		return ""
	}
	return name
}

// ---- установка ----

const edgeKey = `SOFTWARE\Policies\Microsoft\Edge`

// Политики Edge нужны только вместе с расширением: приватный режим его обходит.
var edgePolicies = map[string]uint32{"InPrivateModeAvailability": 1, "BrowserGuestModeEnabled": 0, "BrowserAddProfileEnabled": 0}

type savedSettings struct {
	Values map[string]*uint32 // nil — значения не было
	Force  string             // имя добавленного значения ExtensionInstallForcelist
}

type account struct {
	Name  string
	Admin bool
}

// localAccounts — включённые местные учётные записи.
func localAccounts() ([]account, error) {
	type info struct { // USER_INFO_1
		Name, Password *uint16
		Age, Priv      uint32
		Home, Comment  *uint16
		Flags          uint32
		Script         *uint16
	}
	net := windows.NewLazySystemDLL("netapi32.dll")
	var buf unsafe.Pointer
	var n, total uint32
	if e := call(net, "NetUserEnum", 0, 1, 2, uintptr(unsafe.Pointer(&buf)), ^uintptr(0), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&total)), 0); e != 0 {
		return nil, fmt.Errorf("список учётных записей: %w", syscall.Errno(e))
	}
	defer call(net, "NetApiBufferFree", uintptr(buf))
	var out []account
	for _, u := range unsafe.Slice((*info)(buf), n) {
		if u.Flags&2 == 0 && u.Priv != 0 {
			out = append(out, account{windows.UTF16PtrToString(u.Name), u.Priv == 2})
		}
	}
	return out, nil
}

func installed() bool { return fileExists(filepath.Join(clientDir(), "client.dat")) }

func install(server, code, ext string, student account, seat int) (int, error) {
	if installed() {
		return 0, errors.New("программа уже установлена")
	}
	if err := os.MkdirAll(clientDir(), 0o700); err != nil {
		return 0, err
	}
	undo := func(err error) (int, error) {
		if e := uninstall(); e != nil {
			return 0, fmt.Errorf("%w; откат: %v", err, e)
		}
		return 0, err
	}
	// Только SYSTEM и администраторы: здесь ключ устройства и правила.
	if out, err := hidden("icacls", clientDir(), "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F").CombinedOutput(); err != nil {
		return undo(fmt.Errorf("права на папку: %s", out))
	}
	cfg, err := enroll(server, code, seat)
	if err != nil {
		return undo(fmt.Errorf("привязка: %w", err))
	}
	cfg.Student, cfg.Admin, cfg.ExtID, cfg.Net = student.Name, student.Admin, devExtID, true
	if ext != "" {
		cfg.ExtID = ext
	}
	if err = saveSecret(filepath.Join(clientDir(), "client.dat"), cfg, true); err != nil {
		return undo(err)
	}
	if ext != "" {
		if err = setEdge(ext); err != nil {
			return undo(fmt.Errorf("политики Edge: %w", err))
		}
	}
	if err = copySelf(); err != nil {
		return undo(err)
	}
	m, err := mgr.Connect()
	if err != nil {
		return undo(err)
	}
	defer m.Disconnect()
	s, err := m.CreateService(svcName, studentExe(), mgr.Config{StartType: mgr.StartAutomatic, DisplayName: "Класс: правила урока",
		Description: "Применяет правила урока на учебном ноутбуке. Экран доступен преподавателю только во время урока."}, "service")
	if err != nil {
		return undo(err)
	}
	defer s.Close()
	restart := mgr.RecoveryAction{Type: mgr.ServiceRestart, Delay: 2 * time.Second}
	if err = s.SetRecoveryActions([]mgr.RecoveryAction{restart, restart, restart}, 86400); err == nil {
		err = s.Start()
	}
	if err != nil {
		return undo(err)
	}
	// «Установлено» говорим, только когда служба действительно работает.
	for i := 0; i < 5; i++ {
		time.Sleep(time.Second)
		if q, e := s.Query(); e != nil || q.State != svc.Running {
			b, _ := os.ReadFile(filepath.Join(clientDir(), "service.log"))
			return undo(fmt.Errorf("служба не запустилась. %s", clip(string(b), 300)))
		}
	}
	return cfg.Seat, nil
}

func studentExe() string { return filepath.Join(programDir(), "KlassStudent.exe") }

func copySelf() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.EqualFold(self, studentExe()) {
		return errors.New("запустите новую копию программы, а не установленную")
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(programDir(), 0o755); err != nil {
		return err
	}
	return writeExe(studentExe(), b)
}

func writeExe(to string, b []byte) (err error) {
	for i := 0; i < 20; i++ { // Windows отпускает файл остановленной программы не сразу
		if err = os.WriteFile(to, b, 0o755); err == nil {
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return err
}

// update меняет программу, сохраняя привязку и место.
func update() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := stopService(m)
	if err != nil {
		return err
	}
	defer s.Close()
	old, err := os.ReadFile(studentExe())
	if err != nil {
		return err
	}
	if err = copySelf(); err == nil {
		if err = s.Start(); err == nil {
			return nil
		}
	}
	os.WriteFile(studentExe(), old, 0o755) // прежняя версия возвращается
	if e := s.Start(); e != nil {
		return fmt.Errorf("%w; прежняя версия не запустилась: %v", err, e)
	}
	return fmt.Errorf("оставлена прежняя версия: %w", err)
}

func setEdge(ext string) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, edgeKey, registry.ALL_ACCESS)
	if err != nil {
		return err
	}
	defer k.Close()
	old := savedSettings{Values: map[string]*uint32{}}
	for n := range edgePolicies {
		old.Values[n] = nil
		if v, _, err := k.GetIntegerValue(n); err == nil {
			x := uint32(v)
			old.Values[n] = &x
		} else if !errors.Is(err, registry.ErrNotExist) {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	var fk registry.Key
	if ext != "" { // вне домена Edge принимает здесь только расширения из своего магазина
		if fk, _, err = registry.CreateKey(k, "ExtensionInstallForcelist", registry.ALL_ACCESS); err != nil {
			return err
		}
		defer fk.Close()
		for i := 1; ; i++ {
			old.Force = fmt.Sprint(i)
			if _, _, err := fk.GetStringValue(old.Force); errors.Is(err, registry.ErrNotExist) {
				break
			}
		}
	}
	// Сначала запоминаем прежнее, потом меняем: откат возможен с любого места.
	if err = saveSecret(filepath.Join(clientDir(), "before.dat"), old, true); err != nil {
		return err
	}
	for n, v := range edgePolicies {
		if err = k.SetDWordValue(n, v); err != nil {
			return err
		}
	}
	if ext != "" {
		return fk.SetStringValue(old.Force, ext)
	}
	return nil
}

// addExt подключает расширение на уже установленном месте.
func addExt(id string) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("нужны права администратора: %w", err)
	}
	defer m.Disconnect()
	if err = restoreEdge(); err != nil {
		return err
	}
	if err = setEdge(id); err != nil {
		return err
	}
	var cfg ClientCfg
	p := filepath.Join(clientDir(), "client.dat")
	if err = loadSecret(p, &cfg); err != nil {
		return err
	}
	cfg.ExtID = id
	if err = saveSecret(p, cfg, true); err != nil {
		return err
	}
	s, err := stopService(m)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Start()
}

func restoreEdge() error {
	var old savedSettings
	err := loadSecret(filepath.Join(clientDir(), "before.dat"), &old)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, edgeKey, registry.ALL_ACCESS)
	if err != nil {
		return err
	}
	defer k.Close()
	for n, v := range old.Values {
		if now, _, err := k.GetIntegerValue(n); err != nil || uint32(now) != edgePolicies[n] {
			continue // значение после нас изменил администратор
		}
		if v == nil {
			err = k.DeleteValue(n)
		} else {
			err = k.SetDWordValue(n, *v)
		}
		if err != nil {
			return err
		}
	}
	if old.Force != "" {
		if fk, err := registry.OpenKey(k, "ExtensionInstallForcelist", registry.ALL_ACCESS); err == nil {
			defer fk.Close()
			fk.DeleteValue(old.Force)
		}
	}
	return nil
}

func stopService(m *mgr.Mgr) (*mgr.Service, error) {
	s, err := m.OpenService(svcName)
	if err != nil {
		return nil, err
	}
	s.Control(svc.Stop)
	for i := 0; i < 50; i++ {
		q, err := s.Query()
		if err == nil && q.State == svc.Stopped {
			return s, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	s.Close()
	return nil, errors.New("служба не остановилась")
}

func uninstall() error {
	if !windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("нужны права администратора")
	}
	if self, _ := os.Executable(); strings.EqualFold(self, studentExe()) {
		return errors.New("для удаления запустите скачанный KlassStudent.exe, а не установленную копию")
	}
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := stopService(m)
	if err == nil {
		err = s.Delete()
		s.Close()
	}
	if err != nil && !errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return err
	}
	if err = fwClear(); err != nil {
		return fmt.Errorf("брандмауэр: %w", err)
	}
	if err = restoreLocks(clientDir()); err != nil {
		return fmt.Errorf("запреты урока не сняты, папка данных сохранена: %w", err)
	}
	if err = touchOn(clientDir()); err != nil {
		return fmt.Errorf("сенсорный экран не включён, папка данных сохранена: %w", err)
	}
	if err = restoreEdge(); err != nil {
		return fmt.Errorf("настройки Edge не восстановлены, папка данных сохранена: %w", err)
	}
	if err = os.RemoveAll(programDir()); err != nil {
		return err
	}
	return os.RemoveAll(clientDir())
}

// releaseLocal — аварийное снятие правил администратором без ноутбука преподавателя.
func releaseLocal() error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("нужны права администратора: %w", err)
	}
	defer m.Disconnect()
	s, err := stopService(m)
	if err != nil {
		return err
	}
	defer s.Close()
	if err = os.Remove(filepath.Join(clientDir(), "policy.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return s.Start()
}
