package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const serverName = "klass-coordinator"

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newKey() *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	return k
}

// issue выпускает сертификат; parent == nil — самоподписанный корневой.
func issue(cn string, pub any, parent *x509.Certificate, key *ecdsa.PrivateKey) ([]byte, error) {
	sn, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{
		SerialNumber: sn, Subject: pkix.Name{CommonName: cn},
		// Запас назад — на случай отставших часов ноутбука ученика.
		NotBefore: time.Now().AddDate(-1, 0, 0), NotAfter: time.Now().AddDate(10, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true,
	}
	switch {
	case parent == nil:
		t.IsCA, t.KeyUsage, parent = true, x509.KeyUsageCertSign, t
	case cn == serverName:
		t.DNSNames, t.ExtKeyUsage = []string{cn}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	default:
		t.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	return x509.CreateCertificate(rand.Reader, t, parent, pub, key)
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// Код привязки = 5 байт одноразового токена + 10 байт отпечатка корневого
// сертификата: ноутбук ученика проверяет преподавателя ещё до отправки токена.
func makeCode(ca []byte) (code, token string) {
	tok := make([]byte, 5)
	if _, err := rand.Read(tok); err != nil {
		panic(err)
	}
	fp := sha256.Sum256(ca)
	s := b32.EncodeToString(append(tok, fp[:10]...))
	var parts []string
	for i := 0; i < len(s); i += 4 {
		parts = append(parts, s[i:i+4])
	}
	return strings.Join(parts, "-"), hex.EncodeToString(tok)
}

func parseCode(code string) (token string, fp []byte, err error) {
	b, err := b32.DecodeString(strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code)))
	if err != nil || len(b) != 15 {
		return "", nil, errors.New("неверный код привязки")
	}
	return hex.EncodeToString(b[:5]), b[5:], nil
}

// enroll меняет код на сертификат устройства.
func enroll(addr, code string, seat int) (*ClientCfg, error) {
	token, fp, err := parseCode(code)
	if err != nil {
		return nil, err
	}
	var ca []byte
	conn, err := tls.Dial("tcp", addr, &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true, // цепочку проверяет VerifyConnection по отпечатку из кода
		VerifyConnection: func(cs tls.ConnectionState) error {
			c := cs.PeerCertificates
			if len(c) < 2 {
				return errors.New("нет корневого сертификата")
			}
			if sum := sha256.Sum256(c[1].Raw); !bytes.Equal(sum[:10], fp) {
				return errors.New("это не тот ноутбук преподавателя: отпечаток не совпал")
			}
			pool := x509.NewCertPool()
			pool.AddCert(c[1])
			ca = c[1].Raw
			_, err := c[0].Verify(x509.VerifyOptions{Roots: pool, DNSName: serverName})
			return err
		},
	})
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	key := newKey()
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	l := &link{r: conn, w: conn}
	if err = l.send(Msg{T: "enroll", Enroll: &Enroll{Token: token, Seat: seat, Pub: pub}}); err != nil {
		return nil, err
	}
	m, _, err := l.recv()
	if err != nil {
		return nil, err
	}
	if m.Enroll == nil || m.Enroll.Err != "" {
		if m.Enroll != nil {
			return nil, errors.New(m.Enroll.Err)
		}
		return nil, errors.New("неверный ответ")
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &ClientCfg{Server: addr, Seat: m.Enroll.Seat, CA: ca, Cert: m.Enroll.Cert, Key: kb}, nil
}

// protect/unprotect — DPAPI. machine=true для службы, иначе ключ учётной записи.
func protect(b []byte, machine bool) ([]byte, error) {
	flags := uint32(windows.CRYPTPROTECT_UI_FORBIDDEN)
	if machine {
		flags |= windows.CRYPTPROTECT_LOCAL_MACHINE
	}
	in, out := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}, windows.DataBlob{}
	if err := windows.CryptProtectData(&in, nil, nil, 0, nil, flags, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return bytes.Clone(unsafe.Slice(out.Data, out.Size)), nil
}

func unprotect(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("пустой файл")
	}
	in, out := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}, windows.DataBlob{}
	if err := windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out); err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return bytes.Clone(unsafe.Slice(out.Data, out.Size)), nil
}

func saveSecret(path string, v any, machine bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if b, err = protect(b, machine); err != nil {
		return err
	}
	return writeFile(path, b)
}

func loadSecret(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if b, err = unprotect(b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeFile заменяет файл атомарно: обрыв питания не оставит половину.
func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
