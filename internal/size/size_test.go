package size

import "testing"

func TestExact(t *testing.T) {
	for size, want := range map[int64]string{
		0: "0B", 1: "1B", 1023: "1023B", 1025: "1025B", 1024: "1KB", 1536 << 20: "1536MB", 20 << 30: "20GB", 2048 << 40: "2048TB", 1<<63 - 1: "9223372036854775807B",
	} {
		got := Exact(size)
		if again, err := Parse(got); got != want || err != nil || again != size {
			t.Errorf("%d: %q, want %q, which is read as %d, %v", size, got, want, again, err)
		}
	}
}
