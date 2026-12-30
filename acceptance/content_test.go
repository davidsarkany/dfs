package main

import (
	"bytes"
	"crypto/sha256"
	"reflect"
	"testing"
)

func TestAnyPartOfContentCanBeMadeAgain(t *testing.T) {
	c := newContent("1", 3<<20+5)
	whole := make([]byte, c.size)
	c.fill(whole, 0)
	for _, offset := range []int64{1, 15, 16, 17, 1 << 20, 2<<20 + 3} {
		part := make([]byte, 100_001)
		c.fill(part, offset)
		if !bytes.Equal(part, whole[offset:offset+int64(len(part))]) {
			t.Errorf("the part at %d is different", offset)
		}
	}
	if c.sha256() != sha256.Sum256(whole) {
		t.Error("the SHA-256 is not that of the content")
	}
	if newContent("2", c.size).sha256() == c.sha256() {
		t.Error("another seed makes the same content")
	}
}

func TestPlan(t *testing.T) {
	const chunkSize = 16 << 20
	const size = 200 << 20
	for _, seed := range []string{"1", "2", "3", "4", "5"} {
		planned, err := plan(seed, "upload", size, chunkSize, 4)
		if err != nil {
			t.Fatal(err)
		}
		again, _ := plan(seed, "upload", size, chunkSize, 4)
		if !reflect.DeepEqual(planned, again) {
			t.Errorf("seed %s: two plans, %v and %v", seed, planned, again)
		}
		killed, chunk := 0, int64(0)
		for _, i := range planned {
			if i.at/chunkSize <= chunk || i.at >= size-4*chunkSize {
				t.Errorf("seed %s: a wrong position in %v", seed, planned)
			}
			chunk = i.at / chunkSize
			if i.isKill {
				killed++
			}
		}
		if len(planned) != cuts+kills || killed != kills {
			t.Errorf("seed %s: %v", seed, planned)
		}
	}
	if _, err := plan("1", "upload", 100<<20, chunkSize, 4); err == nil {
		t.Error("there is no room for so many interruptions")
	}
}
