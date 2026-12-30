package main

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/size"
	"github.com/davidsarkany/dfs/internal/store"
)

// settings come from environment variables only.
type settings struct {
	listen  string
	dataDir string

	// Only set for the server.
	baseURL     *url.URL
	maxFileSize int64
	chunkSize   int64
	idLength    int
	minFree     int64
	uploadTTL   time.Duration

	expiredFileTTL time.Duration
	defaultLimits  store.ChosenLimits
	newUserLimits  store.UserLimits

	downloadPasswordMinLength int

	trustedProxies []netip.Prefix
	linkMaxMisses  int
	linkWait       time.Duration
	maxSignIns     int
	logRecipientIP bool
	logSignInIP    bool
}

// maxLinkMisses is the most that DFS_LINK_MAX_MISSES can be. The server remembers
// the time of each of them.
const maxLinkMisses = 100_000

func readSettings(getenv func(string) string) settings {
	return settings{
		listen:  cmp.Or(getenv("DFS_LISTEN"), ":8080"),
		dataDir: cmp.Or(getenv("DFS_DATA_DIR"), "/data"),
	}
}

func readServerSettings(getenv func(string) string) (settings, error) {
	s := readSettings(getenv)
	var err error
	s.baseURL, err = parseBaseURL(getenv("DFS_BASE_URL"))
	if err != nil {
		return settings{}, fmt.Errorf("DFS_BASE_URL: %w", err)
	}
	s.maxFileSize, s.newUserLimits, err = readUserLimits(getenv)
	if err != nil {
		return settings{}, err
	}
	s.chunkSize, err = size.ParsePositive(cmp.Or(getenv("DFS_CHUNK_SIZE"), "16MB"))
	if err != nil {
		return settings{}, fmt.Errorf("DFS_CHUNK_SIZE: %w", err)
	}
	s.idLength, err = strconv.Atoi(cmp.Or(getenv("DFS_ID_LENGTH"), "8"))
	if err != nil || s.idLength < 4 || s.idLength > 64 {
		return settings{}, errors.New("DFS_ID_LENGTH: must be a number from 4 to 64")
	}
	s.minFree, err = size.Parse(cmp.Or(getenv("DFS_MIN_FREE_SPACE"), "5GB"))
	if err != nil {
		return settings{}, fmt.Errorf("DFS_MIN_FREE_SPACE: %w", err)
	}
	s.uploadTTL, err = time.ParseDuration(cmp.Or(getenv("DFS_UPLOAD_TTL"), "24h"))
	if err != nil || s.uploadTTL < time.Second {
		return settings{}, errors.New("DFS_UPLOAD_TTL: must be a time of at least 1s, for example 24h or 90m")
	}
	s.expiredFileTTL, err = time.ParseDuration(cmp.Or(getenv("DFS_EXPIRED_FILE_TTL"), "168h"))
	if err != nil || s.expiredFileTTL < 0 {
		return settings{}, errors.New("DFS_EXPIRED_FILE_TTL: must be a time, for example 168h or 90m, or 0")
	}
	s.defaultLimits.ExpiryDays, err = parseLimit(getenv("DFS_DEFAULT_EXPIRY_DAYS"), store.MaxExpiryDays)
	if err != nil {
		return settings{}, fmt.Errorf("DFS_DEFAULT_EXPIRY_DAYS: %w", err)
	}
	s.defaultLimits.MaxDownloads, err = parseLimit(getenv("DFS_DEFAULT_MAX_DOWNLOADS"), store.MaxMaxDownloads)
	if err != nil {
		return settings{}, fmt.Errorf("DFS_DEFAULT_MAX_DOWNLOADS: %w", err)
	}
	s.downloadPasswordMinLength, err = strconv.Atoi(cmp.Or(getenv("DFS_DOWNLOAD_PASSWORD_MIN_LENGTH"), "8"))
	if err != nil || s.downloadPasswordMinLength < 4 || s.downloadPasswordMinLength > password.MaxLength {
		return settings{}, fmt.Errorf("DFS_DOWNLOAD_PASSWORD_MIN_LENGTH: must be a number from 4 to %d", password.MaxLength)
	}
	s.trustedProxies, err = parseProxies(getenv("DFS_TRUSTED_PROXIES"))
	if err != nil {
		return settings{}, fmt.Errorf("DFS_TRUSTED_PROXIES: %w", err)
	}
	s.linkMaxMisses, err = strconv.Atoi(cmp.Or(getenv("DFS_LINK_MAX_MISSES"), "100"))
	if err != nil || s.linkMaxMisses < 1 || s.linkMaxMisses > maxLinkMisses {
		return settings{}, fmt.Errorf("DFS_LINK_MAX_MISSES: must be a number from 1 to %d", maxLinkMisses)
	}
	s.linkWait, err = time.ParseDuration(cmp.Or(getenv("DFS_LINK_WAIT"), "10m"))
	if err != nil || s.linkWait < time.Second {
		return settings{}, errors.New("DFS_LINK_WAIT: must be a time of at least 1s, for example 10m or 1h")
	}
	s.maxSignIns, err = strconv.Atoi(cmp.Or(getenv("DFS_MAX_SIGN_INS"), "50"))
	if err != nil || s.maxSignIns < 1 {
		return settings{}, errors.New("DFS_MAX_SIGN_INS: must be a number of at least 1")
	}
	s.logRecipientIP, err = strconv.ParseBool(cmp.Or(getenv("DFS_LOG_RECIPIENT_IP"), "false"))
	if err != nil {
		return settings{}, errors.New("DFS_LOG_RECIPIENT_IP: must be true or false")
	}
	s.logSignInIP, err = strconv.ParseBool(cmp.Or(getenv("DFS_LOG_SIGN_IN_IP"), "false"))
	if err != nil {
		return settings{}, errors.New("DFS_LOG_SIGN_IN_IP: must be true or false")
	}
	return s, nil
}

// readUserLimits returns the largest file that the server accepts, and the User Limits of
// every new account, none of which may allow more than that. The command that creates the
// first Admin needs them too.
func readUserLimits(getenv func(string) string) (maxFileSize int64, limits store.UserLimits, err error) {
	maxFileSize, err = size.ParsePositive(cmp.Or(getenv("DFS_MAX_FILE_SIZE"), "10GB"))
	if err != nil {
		return 0, limits, fmt.Errorf("DFS_MAX_FILE_SIZE: %w", err)
	}
	for name, limit := range map[string]*int64{"DFS_USER_MAX_STORAGE": &limits.MaxStorage, "DFS_USER_MAX_FILE_SIZE": &limits.MaxFileSize} {
		value := getenv(name)
		if value == "" {
			continue
		}
		if *limit, err = size.ParsePositive(value); err == nil && *limit > store.MaxUserSize {
			err = fmt.Errorf("must not be larger than %s", size.Exact(store.MaxUserSize))
		}
		if err != nil {
			return 0, limits, fmt.Errorf("%s: %w", name, err)
		}
	}
	if limits.MaxFileSize > maxFileSize {
		return 0, limits, errors.New("DFS_USER_MAX_FILE_SIZE: must not be larger than DFS_MAX_FILE_SIZE")
	}
	limits.MaxExpiryDays, err = parseLimit(getenv("DFS_USER_MAX_EXPIRY_DAYS"), store.MaxExpiryDays)
	if err != nil {
		return 0, limits, fmt.Errorf("DFS_USER_MAX_EXPIRY_DAYS: %w", err)
	}
	return maxFileSize, limits, nil
}

// parseLimit reads a number from 1 to most. An empty value stands for no limit.
func parseLimit(value string, most int64) (int64, error) {
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 1 || n > most {
		return 0, fmt.Errorf("must be a whole number from 1 to %d, or empty for no limit", most)
	}
	return n, nil
}

// parseProxies reads IP addresses and networks, separated by commas.
func parseProxies(value string) ([]netip.Prefix, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var proxies []netip.Prefix
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		proxy, err := netip.ParsePrefix(entry)
		if address, addressErr := netip.ParseAddr(entry); addressErr == nil && address.Zone() == "" {
			proxy, err = netip.PrefixFrom(address, address.BitLen()), nil
		}
		if err != nil {
			return nil, fmt.Errorf("%q is neither an IP address like 172.18.0.1 nor a network like 172.18.0.0/16; separate several with commas", entry)
		}
		if proxy != proxy.Masked() {
			// It could mean one address or the whole network. That is a big difference.
			return nil, fmt.Errorf("%q is ambiguous: write %s for the network, or %s for the one address", entry, proxy.Masked(), proxy.Addr())
		}
		if proxy.Addr().Is4In6() { // the server sees such addresses as IPv4
			proxy = netip.PrefixFrom(proxy.Addr().Unmap(), proxy.Bits()-96)
		}
		proxies = append(proxies, proxy)
	}
	return proxies, nil
}

func parseBaseURL(value string) (*url.URL, error) {
	if value == "" {
		return nil, errors.New("required, for example https://files.example.com")
	}
	u, err := url.Parse(value)
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("must start with http:// or https:// and a host name")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, errors.New("must be only a scheme and a host name; sub-paths are not supported")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host}, nil
}

// healthURL is where a process on the same machine reaches the health endpoint.
func (s settings) healthURL() (string, error) {
	host, port, err := net.SplitHostPort(s.listen)
	if err != nil {
		return "", fmt.Errorf("DFS_LISTEN: %w", err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/-/health", nil
}
