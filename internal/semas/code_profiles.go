package semas

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// CodeProfilesPrefix identifies the stored selection of multiple connections.
const CodeProfilesPrefix = "code2:"

const singleCodeProfilePrefix = "code1:"

func validCodeProfile(id string) bool {
	digest, ok := strings.CutPrefix(id, singleCodeProfilePrefix)
	if !ok || len(digest) != sha256.Size*2 || digest != strings.ToLower(digest) {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

// CodeProfiles returns the connection IDs in a stored route. Inheritance,
// disabled memory, and older non-profile routes have no connection IDs here.
func CodeProfiles(route string) []string {
	if validCodeProfile(route) {
		return []string{route}
	}
	raw, ok := strings.CutPrefix(route, CodeProfilesPrefix)
	if !ok {
		return nil
	}
	profiles := strings.Split(raw, ",")
	if len(profiles) < 2 {
		return nil
	}
	stored, err := CodeProfileRoute(profiles)
	if err != nil || stored != route {
		return nil
	}
	return profiles
}

// CodeProfileRoute serializes an explicit, nonempty selection. Its first
// connection is the primary one and the remaining connections are replicas.
func CodeProfileRoute(ids []string) (string, error) {
	if len(ids) == 0 {
		return "", errors.New("выберите хотя бы одно подключение памяти")
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !validCodeProfile(id) || seen[id] {
			return "", errors.New("неверный список подключений памяти")
		}
		seen[id] = true
	}
	if len(ids) == 1 {
		return ids[0], nil
	}
	return CodeProfilesPrefix + strings.Join(ids, ","), nil
}
