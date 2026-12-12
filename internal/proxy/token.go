package proxy

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// TokenPath is where aswap keeps the proxy's client token.
func TokenPath(home string) string {
	return filepath.Join(home, "proxy_token")
}

// LoadOrCreateToken reads the proxy token, creating one on first run.
// The token only authenticates clients of the local proxy; upstream API
// keys live in the environment and are never stored here.
func LoadOrCreateToken(home string) (string, error) {
	path := TokenPath(home)
	b, err := os.ReadFile(path)
	if err == nil {
		if t := strings.TrimSpace(string(b)); t != "" {
			return t, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := hex.EncodeToString(buf)
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", err
	}
	return token, nil
}
