package browserbridge

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"skiff/internal/contexts/transfer/infrastructure/persistence"
)

// Connection owns a per-user loopback listener. The saved port and random key
// are created only when the user chooses to pair, and survive desktop restarts.
type Connection struct {
	mu       sync.Mutex
	path     string
	submit   Submit
	server   *http.Server
	listener net.Listener
	code     string
}

func New(directory string, submit Submit) *Connection {
	return &Connection{path: filepath.Join(directory, "browser-pairing"), submit: submit}
}
func (b *Connection) Restore() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server != nil {
		return nil
	}
	data, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	port, key, _ := strings.Cut(string(data), ".")
	number, err := strconv.Atoi(port)
	raw, invalid := hex.DecodeString(key)
	if err != nil || number < 1 || number > 65535 || invalid != nil || len(raw) != 32 {
		return os.ErrInvalid
	}
	return b.listen(port, key, false)
}
func (b *Connection) Enable() (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.server == nil {
		var key [32]byte
		rand.Read(key[:])
		if err := b.listen("0", hex.EncodeToString(key[:]), true); err != nil {
			return "", err
		}
	}
	return b.code, nil
}

// Caller holds mu. Persist the available address before accepting requests.
func (b *Connection) listen(port, key string, save bool) error {
	l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return err
	}
	code := strconv.Itoa(l.Addr().(*net.TCPAddr).Port) + "." + key
	if save {
		if err := persistence.WriteAtomic(b.path, []byte(code)); err != nil {
			l.Close()
			return err
		}
	}
	server := &http.Server{Handler: Handler(key, b.submit), ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	b.server, b.listener, b.code = server, l, code
	go server.Serve(l)
	return nil
}
func (b *Connection) Disable() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := os.Remove(b.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	b.close()
	return nil
}
func (b *Connection) Close() { b.mu.Lock(); defer b.mu.Unlock(); b.close() }
func (b *Connection) close() {
	if b.server != nil {
		b.server.Close()
		b.listener.Close()
		b.server, b.listener, b.code = nil, nil, ""
	}
}
