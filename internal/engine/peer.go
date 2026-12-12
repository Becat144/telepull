package engine

import (
	"errors"
	"strconv"
	"strings"
)

func FormatPeerKey(peerType string, rawID int64) string {
	if rawID > 0 {
		switch peerType {
		case "saved", "user", "chat", "channel":
			return peerType + ":" + strconv.FormatInt(rawID, 10)
		}
	}
	return ""
}

func ParsePeerKey(key string) (string, int64, error) {
	k, n, _ := strings.Cut(key, ":")
	id, err := strconv.ParseInt(n, 10, 64)
	if err != nil || key == "" || FormatPeerKey(k, id) != key {
		return "", 0, errors.New("对话标识无效")
	}
	return k, id, nil
}
