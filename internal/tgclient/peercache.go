package tgclient

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
)

// peerCache keeps "user id → access hash" between processes.
//
// A user account can only address another user with that user's access hash,
// which Telegram hands out when the user is looked up (telegram_user) or
// seen in a chat. Terraform reads data sources while planning and applies in
// a different process — always, when a saved plan is applied — so without
// this the apply would know the id from the plan and nothing else.
//
// The hashes are identifiers that are only valid for this one account; they
// are not credentials and give no access by themselves. The file sits in the
// user's cache directory, mode 0600, and can be deleted at any time: the
// next plan fills it again. Failing to read or write it is never an error.
type peerCache struct {
	path string
}

// DefaultPeerCacheFile is where the cache lives unless configured otherwise.
func DefaultPeerCacheFile() string {
	dir, err := os.UserCacheDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "terraform-provider-telegram", "peers.json")
}

func (c *peerCache) file() string {
	if c.path != "" {
		return c.path
	}
	return DefaultPeerCacheFile()
}

// The file: account id → user id → access hash, all as decimal strings.
type peerFile map[string]map[string]string

func (c *peerCache) read() peerFile {
	out := peerFile{}
	file := c.file()
	if file == "" {
		return out
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return out
	}
	if json.Unmarshal(data, &out) != nil {
		return peerFile{}
	}
	return out
}

func (c *peerCache) load(self int64) map[int64]int64 {
	out := map[int64]int64{}
	for id, hash := range c.read()[strconv.FormatInt(self, 10)] {
		i, err1 := strconv.ParseInt(id, 10, 64)
		h, err2 := strconv.ParseInt(hash, 10, 64)
		if err1 == nil && err2 == nil && h != 0 {
			out[i] = h
		}
	}
	return out
}

func (c *peerCache) save(self int64, users map[int64]int64) {
	file := c.file()
	if file == "" || self == 0 {
		return
	}
	all := c.read()
	mine := all[strconv.FormatInt(self, 10)]
	if mine == nil {
		mine = map[string]string{}
	}
	for id, hash := range users {
		mine[strconv.FormatInt(id, 10)] = strconv.FormatInt(hash, 10)
	}
	all[strconv.FormatInt(self, 10)] = mine
	data, err := json.Marshal(all)
	if err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(file), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(file), ".peers-*")
	if err != nil {
		return
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return
	}
	if tmp.Chmod(0o600) != nil || tmp.Close() != nil {
		return
	}
	_ = os.Rename(tmp.Name(), file)
}
