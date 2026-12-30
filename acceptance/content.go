package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
)

// content is what the test uploads. It exists nowhere as a whole: any part of it can be made
// again from the seed. No two blocks of 16 bytes are the same, so a part in the wrong place
// changes the SHA-256.
type content struct {
	block cipher.Block
	size  int64
}

func newContent(seed string, size int64) content {
	key := sha256.Sum256([]byte("content " + seed))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		panic(err) // the key has the right length
	}
	return content{block, size}
}

// fill makes the part that begins at offset.
func (c content) fill(part []byte, offset int64) {
	var counter, skipped [aes.BlockSize]byte
	binary.BigEndian.PutUint64(counter[8:], uint64(offset/aes.BlockSize))
	stream := cipher.NewCTR(c.block, counter[:])
	stream.XORKeyStream(skipped[:offset%aes.BlockSize], skipped[:offset%aes.BlockSize])
	clear(part)
	stream.XORKeyStream(part, part)
}

func (c content) sha256() [sha256.Size]byte {
	h := sha256.New()
	part := make([]byte, 1<<20)
	for offset := int64(0); offset < c.size; offset += int64(len(part)) {
		part = part[:min(int64(len(part)), c.size-offset)]
		c.fill(part, offset)
		h.Write(part)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

// In each direction.
const (
	cuts  = 5
	kills = 2
)

// interruption is planned for the moment when a transfer has reached a position.
type interruption struct {
	at     int64
	isKill bool // of the server; otherwise the connection is cut
}

// plan chooses the interruptions of one direction. Each is well inside of a chunk of its own, but
// not in the first one, where there is nothing to lose yet, nor in the last ones, as many as
// tail says.
func plan(seed, direction string, size, chunkSize, tail int64) ([]interruption, error) {
	possible := int(size/chunkSize - 1 - tail)
	if possible < cuts+kills {
		return nil, fmt.Errorf("%d bytes are too few for %d interruptions; take at least 200MB", size, cuts+kills)
	}
	random := rand.New(rand.NewChaCha8(sha256.Sum256([]byte(direction + " " + seed))))
	chunks := random.Perm(possible)[:cuts+kills]
	planned := make([]interruption, len(chunks))
	for i, chunk := range chunks { // in random order, so the kills are anywhere
		planned[i] = interruption{
			at:     int64(chunk+1)*chunkSize + chunkSize/10 + random.Int64N(chunkSize*8/10),
			isKill: i < kills,
		}
	}
	slices.SortFunc(planned, func(a, b interruption) int { return int(a.at/chunkSize - b.at/chunkSize) })
	return planned, nil
}
