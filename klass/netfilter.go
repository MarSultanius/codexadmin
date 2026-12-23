package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"klass/slices"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Сетевой фильтр: браузеры ученика выходят в интернет через службу на 127.0.0.1.
// Видны только имена узлов. HTTPS не расшифровывается, адреса страниц не известны и не хранятся.
const proxyAddr = "127.0.0.1:47903"
const pacURL = "http://" + proxyAddr + "/klass.pac"

// Служба недоступна → файл PAC не загрузится и браузер пойдёт напрямую: настройка не оставит ученика без сети.
const pacBody = `function FindProxyForURL(url, host) {
  if (isPlainHostName(host) || host === "127.0.0.1" || /^(10\.|192\.168\.|169\.254\.|172\.(1[6-9]|2\d|3[01])\.)/.test(host) || /\.local$/.test(host)) return "DIRECT";
  return "PROXY ` + proxyAddr + `";
}`

type netFilter struct {
	mu    sync.Mutex
	conns map[*tunnel]struct{}
	sites map[string]int64 // узел → последнее обращение, только в памяти
	fw    []string         // программы, которым закрыт прямой выход
	fwOff bool             // закрыт весь внешний интернет
	fwErr string
	fwMu  sync.Mutex
}

type tunnel struct {
	host string
	c    net.Conn
}

func (c *Client) hostBan(host string) *WebRule {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	c.mu.Lock()
	defer c.mu.Unlock()
	n := nowMs()
	return decideHost(c.pol.webRules(n), c.pol.active(n), host, time.Since(c.ext.last) < 40*time.Second)
}

func privateHost(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

func (c *Client) proxyHandler() http.Handler {
	tr := &http.Transport{Proxy: nil, DialContext: func(_ context.Context, _, a string) (net.Conn, error) { return dialPublic(a) }, IdleConnTimeout: 30 * time.Second}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect && !r.URL.IsAbs() {
			if r.URL.Path != "/klass.pac" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
			io.WriteString(w, pacBody)
			return
		}
		host := strings.ToLower(r.URL.Hostname())
		if host == "" || privateHost(host) || host == "localhost" { // фильтр не должен давать доступ к местным службам от имени SYSTEM
			http.Error(w, "местный адрес", http.StatusForbidden)
			return
		}
		c.net.touch(host)
		var ban *WebRule
		if r.Method == http.MethodConnect {
			ban = c.hostBan(host)
		} else {
			c.mu.Lock()
			ban = decide(c.pol.webRules(nowMs()), r.URL.String())
			c.mu.Unlock()
		}
		if ban != nil {
			c.siteBlocked(host, ban)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<!doctype html><meta charset=utf-8><title>Сайт закрыт</title><body style='font:20px Segoe UI;margin:10vh 8vw;background:#f3f1ea;color:#1d2a26'><h1>Сайт закрыт преподавателем</h1><p>Попросить доступ можно через полоску внизу экрана.")
			return
		}
		if r.Method == http.MethodConnect {
			c.net.connect(w, r, host)
			return
		}
		r.RequestURI = ""
		for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Upgrade", "Te", "Trailer"} {
			r.Header.Del(h)
		}
		resp, err := tr.RoundTrip(r)
		if err != nil {
			http.Error(w, "сайт недоступен", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
}

// testHosts — адрес, куда dev-client ведёт узлы *.test при проверке на одном компьютере.
var testHosts string

func dialPublic(addr string) (net.Conn, error) {
	if h, _, _ := net.SplitHostPort(addr); testHosts != "" && strings.HasSuffix(h, ".test") {
		return net.DialTimeout("tcp", testHosts, 5*time.Second)
	}
	d := net.Dialer{Timeout: 10 * time.Second, Control: func(_, a string, _ syscall.RawConn) error {
		if h, _, _ := net.SplitHostPort(a); privateHost(h) { // внешнее имя, указывающее на местный адрес
			return errors.New("местный адрес")
		}
		return nil
	}}
	return d.Dial("tcp", addr)
}

func (n *netFilter) connect(w http.ResponseWriter, r *http.Request, host string) {
	up, err := dialPublic(r.Host)
	if err != nil {
		http.Error(w, "сайт недоступен", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		up.Close()
		return
	}
	down, buf, err := hj.Hijack()
	if err != nil {
		up.Close()
		return
	}
	down.SetDeadline(time.Time{})
	t := &tunnel{host, down}
	n.mu.Lock()
	n.conns[t] = struct{}{}
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		delete(n.conns, t)
		n.mu.Unlock()
		down.Close()
		up.Close()
	}()
	io.WriteString(down, "HTTP/1.1 200 OK\r\n\r\n")
	go func() {
		io.Copy(up, buf)
		if tc, ok := up.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()
	io.Copy(down, up)
}

func (n *netFilter) touch(host string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.sites) > 500 {
		n.sites = map[string]int64{}
	}
	n.sites[host] = nowMs()
}

// recent — узлы, с которыми браузеры работают сейчас или работали в последнюю минуту.
func (n *netFilter) recent() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := map[string]bool{}
	for t := range n.conns {
		m[t.host] = true
	}
	for h, at := range n.sites {
		if nowMs()-at < 60000 {
			m[h] = true
		}
	}
	out := []string{}
	for h := range m {
		out = append(out, h)
	}
	slices.Sort(out)
	if len(out) > 60 {
		out = out[:60]
	}
	return out
}

// recheck рвёт уже открытые соединения с узлами, которые стали запрещены.
func (c *Client) recheck() {
	c.net.mu.Lock()
	var ts []*tunnel
	for t := range c.net.conns {
		ts = append(ts, t)
	}
	c.net.mu.Unlock()
	for _, t := range ts {
		if c.hostBan(t.host) != nil {
			t.c.Close()
		}
	}
}

// ---- брандмауэр: браузер с фильтром в обход не выйдет ----

const fwRule = "Klass: правила урока"

// Все внешние адреса без частных сетей: связь с преподавателем и местными серверами остаётся.
const publicNets = "1.0.0.0-9.255.255.255,11.0.0.0-126.255.255.255,128.0.0.0-169.253.255.255,169.255.0.0-172.15.255.255,172.32.0.0-192.167.255.255,192.169.0.0-223.255.255.255,2000::/3"

func hidden(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	return cmd
}

func fwClear() error {
	// Код возврата 1 означает и «правил нет», поэтому ошибкой считаем только невозможность запуска.
	err := hidden("netsh", "advfirewall", "firewall", "delete", "rule", "name="+fwRule).Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return nil
	}
	return err
}

func fwBlock(program string) error {
	a := []string{"advfirewall", "firewall", "add", "rule", "name=" + fwRule, "dir=out", "action=block", "remoteip=" + publicNets}
	if program != "" {
		a = append(a, "program="+program)
	}
	return hidden("netsh", a...).Run()
}

func fwEnabled() bool { // выключенный брандмауэр не должен выглядеть готовностью
	for _, p := range []string{"StandardProfile", "PublicProfile"} {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy\`+p, registry.QUERY_VALUE)
		if err != nil {
			return false
		}
		v, _, err := k.GetIntegerValue("EnableFirewall")
		k.Close()
		if err != nil || v == 0 {
			return false
		}
	}
	return true
}

// browserPaths — установленные браузеры, включая поставленные только для ученика.
func browserPaths(sid string) []string {
	out := []string{}
	add := func(root registry.Key, base string, view uint32) {
		k, err := registry.OpenKey(root, base, registry.ENUMERATE_SUB_KEYS|view)
		if err != nil {
			return
		}
		defer k.Close()
		names, _ := k.ReadSubKeyNames(-1)
		for _, n := range names {
			c, err := registry.OpenKey(root, base+`\`+n+`\shell\open\command`, registry.QUERY_VALUE|view)
			if err != nil {
				continue
			}
			v, _, err := c.GetStringValue("")
			c.Close()
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if i := strings.Index(strings.ToLower(v), ".exe"); err == nil && i > 0 {
				if v = v[:i+4]; !slices.Contains(out, strings.ToLower(v)) {
					out = append(out, strings.ToLower(v))
				}
			}
		}
	}
	const base = `SOFTWARE\Clients\StartMenuInternet`
	add(registry.LOCAL_MACHINE, base, registry.WOW64_64KEY)
	add(registry.LOCAL_MACHINE, base, registry.WOW64_32KEY)
	if sid != "" {
		add(registry.USERS, sid+`\`+base, 0)
	}
	return out
}

// syncNet приводит брандмауэр к правилам урока. Вызывается раз в несколько секунд.
func (c *Client) syncNet() {
	if !c.cfg.Net {
		return
	}
	c.mu.Lock()
	want := c.wantNet()
	off := want && c.pol.Lesson != nil && c.pol.Lesson.NetOff
	sid, ready := c.sid, c.ainfo.Proxy
	c.mu.Unlock()
	n := &c.net
	n.fwMu.Lock()
	defer n.fwMu.Unlock()
	msg := ""
	defer func() { n.setErr(msg) }()
	fail := func(err error) {
		if err != nil {
			log.Println("брандмауэр:", err)
			msg = "Брандмауэр Windows не принял правило: браузер может обойти фильтр."
		}
	}
	if !want {
		if len(n.fw) > 0 || n.fwOff {
			if err := fwClear(); err != nil {
				fail(err)
				return
			}
			n.fw, n.fwOff = nil, false
		}
		return
	}
	if !fwEnabled() {
		msg = "Брандмауэр Windows выключен: браузер может обойти фильтр."
		return
	}
	if n.fwOff && !off { // отменить можно только всё сразу
		fail(fwClear())
		n.fw, n.fwOff = nil, false
	}
	if off && !n.fwOff {
		if err := fwBlock(""); err != nil {
			fail(err)
		} else {
			n.fwOff = true
		}
	}
	if !ready && len(n.fw) == 0 { // пока браузеры не переведены на фильтр, прямой выход закрывать рано: ученик останется без интернета
		return
	}
	for _, p := range append(browserPaths(sid), c.apps.browserFiles()...) {
		if slices.Contains(n.fw, p) {
			continue
		}
		if err := fwBlock(p); err != nil {
			fail(err)
			continue
		}
		n.fw = append(n.fw, p)
	}
}

func (n *netFilter) setErr(s string) {
	n.mu.Lock()
	n.fwErr = s
	n.mu.Unlock()
}

// wantNet: фильтр нужен, только пока действует хоть одно правило сайтов. Под c.mu.
func (c *Client) wantNet() bool { return len(c.pol.webRules(nowMs())) > 0 }
