package main

import (
	"fmt"
	"testing"
)

func TestTrustedProxiesSetting(t *testing.T) {
	for value, want := range map[string]string{
		"":           "[]",
		" ":          "[]",
		"172.18.0.1": "[172.18.0.1/32]",
		"172.18.0.0/16, 10.0.0.1,2001:db8::1,fd00::/8": "[172.18.0.0/16 10.0.0.1/32 2001:db8::1/128 fd00::/8]",
		"::ffff:10.0.0.1, ::ffff:10.0.0.0/104":         "[10.0.0.1/32 10.0.0.0/8]",
	} {
		got, err := parseProxies(value)
		if err != nil || fmt.Sprint(got) != want {
			t.Errorf("%q: got %v, %v, want %s", value, got, err, want)
		}
	}
}
