package tgclient

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gotd/td/session"
)

// DefaultSessionFile is where telegram-auth writes the session and where the
// provider looks for it when nothing else is configured.
func DefaultSessionFile() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		dir = "."
	}
	return filepath.Join(dir, "terraform-provider-telegram", "session.json")
}

// SessionStorage builds gotd's session storage from either the session itself
// (the JSON gotd writes, or that JSON base64-encoded: what `telegram-auth
// export` prints) or a path to the session file.
func SessionStorage(inline, file string) (session.Storage, error) {
	if inline != "" {
		data, err := DecodeSession(inline)
		if err != nil {
			return nil, err
		}
		mem := &session.StorageMemory{}
		if err := mem.StoreSession(context.Background(), data); err != nil {
			return nil, err
		}
		return mem, nil
	}
	if file == "" {
		file = DefaultSessionFile()
	}
	if strings.HasPrefix(file, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			file = filepath.Join(home, file[2:])
		}
	}
	info, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: session file %s does not exist; run `telegram-auth login` first", ErrUnauthorized, file)
	}
	if err != nil {
		return nil, fmt.Errorf("session file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("session file %s is readable by other users (mode %04o); it gives full access to the Telegram account: chmod 600 it", file, info.Mode().Perm())
	}
	return &session.FileStorage{Path: file}, nil
}

// DecodeSession returns the session JSON from its inline form.
func DecodeSession(inline string) ([]byte, error) {
	s := strings.TrimSpace(inline)
	if strings.HasPrefix(s, "{") {
		if !json.Valid([]byte(s)) {
			return nil, errors.New("session: not valid JSON")
		}
		return []byte(s), nil
	}
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		// Never echo the value: it is a credential.
		return nil, errors.New("session: expected the session JSON or its base64 encoding (the output of `telegram-auth export`)")
	}
	if !json.Valid(data) {
		return nil, errors.New("session: the base64 value does not decode to a session")
	}
	return data, nil
}

// EncodeSession is the inverse of DecodeSession: one line, safe for a CI secret.
func EncodeSession(data []byte) string {
	return base64.StdEncoding.EncodeToString(data)
}
