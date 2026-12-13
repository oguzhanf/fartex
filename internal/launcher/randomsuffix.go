package launcher

import (
	"crypto/rand"
	"encoding/hex"
)

func randomSuffix() string {
	var raw [6]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}
