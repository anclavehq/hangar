package harness

import (
	"crypto/sha256"
	"encoding/hex"
	"math/rand/v2"
)

type Content struct {
	Seed         uint64 `json:"seed"`
	Size         int64  `json:"size"`
	Compressible bool   `json:"compressible"`
}

func (c Content) Bytes() []byte {
	out := make([]byte, c.Size)
	if c.Compressible {
		fillText(out, c.Seed)
		return out
	}

	_, _ = rand.NewChaCha8(seedBytes(c.Seed)).Read(out)
	return out
}

func (c Content) SHA256() string {
	return SHA256Hex(c.Bytes())
}

func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func fillText(out []byte, seed uint64) {
	words := []string{"hangar ", "object ", "storage ", "chunk ", "dedup ", "pebble ", "version ", "bucket "}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

	for off := 0; off < len(out); {
		off += copy(out[off:], words[rng.IntN(len(words))])
	}
}

func seedBytes(seed uint64) [32]byte {
	var key [32]byte
	for i := range 4 {
		v := seed + uint64(i)*0x9e3779b97f4a7c15
		for j := range 8 {
			key[i*8+j] = byte(v >> (8 * j))
		}
	}
	return key
}
