package server

import (
	"net/http"
	"net/netip"
	"testing"
)

func TestClientAddress(t *testing.T) {
	trusted := []netip.Prefix{
		netip.MustParsePrefix("172.18.0.0/16"),
		netip.MustParsePrefix("198.51.100.7/32"),
		netip.MustParsePrefix("2001:db8:1::/48"),
	}
	for name, c := range map[string]struct {
		peer      string
		forwarded []string // one per header line
		want      string
	}{
		"no proxy":                         {"203.0.113.5:4000", nil, "203.0.113.5"},
		"untrusted source":                 {"203.0.113.5:4000", []string{"192.0.2.1"}, "203.0.113.5"},
		"trusted proxy":                    {"172.18.0.1:4000", []string{"192.0.2.1"}, "192.0.2.1"},
		"trusted IPv6 proxy":               {"[2001:db8:1::5]:4000", []string{"2001:db8:9::1"}, "2001:db8:9::1"},
		"no header":                        {"172.18.0.1:4000", nil, "172.18.0.1"},
		"empty header":                     {"172.18.0.1:4000", []string{""}, "172.18.0.1"},
		"forged entry before":              {"172.18.0.1:4000", []string{"10.9.9.9, 192.0.2.1"}, "192.0.2.1"},
		"forged entry of a trusted proxy":  {"172.18.0.1:4000", []string{"198.51.100.7, 192.0.2.1"}, "192.0.2.1"},
		"forged header line before":        {"172.18.0.1:4000", []string{"10.9.9.9", "192.0.2.1"}, "192.0.2.1"},
		"two proxies":                      {"172.18.0.1:4000", []string{"10.9.9.9, 192.0.2.1, 198.51.100.7"}, "192.0.2.1"},
		"two proxies on two lines":         {"172.18.0.1:4000", []string{"10.9.9.9, 192.0.2.1", "198.51.100.7"}, "192.0.2.1"},
		"second proxy is not trusted":      {"172.18.0.1:4000", []string{"192.0.2.1, 198.51.100.8"}, "198.51.100.8"},
		"client on a trusted machine":      {"172.18.0.1:4000", []string{"198.51.100.7"}, "198.51.100.7"},
		"malformed entry":                  {"172.18.0.1:4000", []string{"192.0.2.1, unknown"}, "172.18.0.1"},
		"malformed entry behind two hops":  {"172.18.0.1:4000", []string{"192.0.2.1, nonsense, 198.51.100.7"}, "198.51.100.7"},
		"forged malformed entry":           {"172.18.0.1:4000", []string{"nonsense, 192.0.2.1"}, "192.0.2.1"},
		"port":                             {"172.18.0.1:4000", []string{"192.0.2.1:5000"}, "192.0.2.1"},
		"IPv6":                             {"172.18.0.1:4000", []string{"2001:db8::1"}, "2001:db8::1"},
		"IPv6 in brackets":                 {"172.18.0.1:4000", []string{"[2001:db8::1]"}, "2001:db8::1"},
		"IPv6 with port":                   {"172.18.0.1:4000", []string{"[2001:db8::1]:5000"}, "2001:db8::1"},
		"IPv4 written as IPv6":             {"172.18.0.1:4000", []string{"::ffff:192.0.2.1"}, "192.0.2.1"},
		"trusted IPv4 proxy seen as IPv6":  {"[::ffff:172.18.0.1]:4000", []string{"192.0.2.1"}, "192.0.2.1"},
		"trusted proxy named as IPv6":      {"172.18.0.1:4000", []string{"192.0.2.1, ::ffff:198.51.100.7"}, "192.0.2.1"},
		"link-local address with its zone": {"[fe80::1%eth0]:4000", nil, "fe80::1"},
	} {
		t.Run(name, func(t *testing.T) {
			r := &http.Request{RemoteAddr: c.peer, Header: http.Header{"X-Forwarded-For": c.forwarded}}
			if got := clientAddress(r, trusted).String(); got != c.want {
				t.Errorf("got %s, want %s", got, c.want)
			}
		})
	}
}

func TestAddressGroup(t *testing.T) {
	for address, want := range map[string]string{
		"192.0.2.1":              "192.0.2.1/32",
		"2001:db8:1:2::1":        "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::abc": "2001:db8:1:2::/64",
		"2001:db8:1:3::1":        "2001:db8:1:3::/64",
	} {
		if got := addressGroup(netip.MustParseAddr(address)).String(); got != want {
			t.Errorf("%s: got %s, want %s", address, got, want)
		}
	}
}
