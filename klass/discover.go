package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"time"
)

// Поиск ноутбука преподавателя в сети класса: адрес может смениться после перезапуска роутера.
// Ответу не верим: дальше соединение всё равно проверяет сертификат.
var findHost, findPort = "", "47902"

func findQuery(fp []byte) []byte { return []byte("klass?" + hex.EncodeToString(fp)) }

func (c *Coord) answerFind(listen string) {
	pc, err := net.ListenPacket("udp4", findHost+":"+findPort)
	if err != nil {
		return
	}
	_, port, _ := net.SplitHostPort(listen)
	sum := sha256.Sum256(c.st.CA)
	want := findQuery(sum[:10])
	b := make([]byte, 256)
	for {
		n, from, err := pc.ReadFrom(b)
		if err != nil {
			return
		}
		if u, ok := from.(*net.UDPAddr); ok && (u.IP.IsPrivate() || u.IP.IsLoopback() || u.IP.IsLinkLocalUnicast()) && bytes.Equal(b[:n], want) {
			pc.WriteTo([]byte("klass!"+port), from)
		}
	}
}

func broadcasts() []string {
	out := []string{"255.255.255.255", "127.0.0.1"}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		n, ok := a.(*net.IPNet)
		if !ok || n.IP.To4() == nil || !n.IP.IsPrivate() {
			continue
		}
		ip, m := n.IP.To4(), n.Mask
		b := make(net.IP, 4)
		for i := range b {
			b[i] = ip[i] | ^m[len(m)-4+i]
		}
		out = append(out, b.String())
	}
	return out
}

// find возвращает адрес координатора с таким отпечатком или пустую строку.
func find(fp []byte) string {
	pc, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return ""
	}
	defer pc.Close()
	for _, b := range broadcasts() {
		if a, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(b, findPort)); err == nil {
			pc.WriteTo(findQuery(fp), a)
		}
	}
	pc.SetReadDeadline(time.Now().Add(1500 * time.Millisecond))
	b := make([]byte, 64)
	for {
		n, from, err := pc.ReadFrom(b)
		if err != nil {
			return ""
		}
		if u, ok := from.(*net.UDPAddr); ok && bytes.HasPrefix(b[:n], []byte("klass!")) {
			return net.JoinHostPort(u.IP.String(), string(b[6:n]))
		}
	}
}

func (c *Client) rediscover() {
	sum := sha256.Sum256(c.cfg.CA)
	if a := find(sum[:10]); a != "" {
		c.mu.Lock()
		c.cfg.Server = a
		c.mu.Unlock()
	}
}
