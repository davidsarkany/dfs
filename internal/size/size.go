// Package size reads and writes sizes the way people enter them, like "16MB". Units are
// powers of 1024, as in Nginx.
package size

import (
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
)

var valid = regexp.MustCompile("^([0-9]+) ?([KMGT]?)B$")

// Parse returns the number of bytes.
func Parse(value string) (int64, error) {
	parts := valid.FindStringSubmatch(strings.ToUpper(value))
	if parts == nil {
		return 0, errors.New("must be a whole number with a unit: B, KB, MB, GB or TB")
	}
	unit := int64(1)
	if parts[2] != "" {
		unit <<= 10 * (1 + strings.Index("KMGT", parts[2]))
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || n > math.MaxInt64/unit {
		return 0, errors.New("is too large")
	}
	return n * unit, nil
}

// ParsePositive is Parse for sizes that must not be zero.
func ParsePositive(value string) (int64, error) {
	n, err := Parse(value)
	if err == nil && n == 0 {
		err = errors.New("must not be zero")
	}
	return n, err
}

// Exact writes a size so that Parse reads the same again, with the largest unit for which
// it is a whole number.
func Exact(size int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	unit := 0
	for size > 0 && size%1024 == 0 && unit < len(units)-1 {
		size /= 1024
		unit++
	}
	return strconv.FormatInt(size, 10) + units[unit]
}

// Rounded writes a size for people, with at most one decimal place.
func Rounded(size int64) string {
	value, unit := float64(size), 0
	units := []string{"B", "KB", "MB", "GB", "TB"}
	for value >= 1023.95 && unit < len(units)-1 { // it would be shown as 1024
		value /= 1024
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(value, 'f', 1, 64), ".0") + " " + units[unit]
}
