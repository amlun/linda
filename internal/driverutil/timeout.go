// Package driverutil contains URL parsing shared by built-in drivers.
package driverutil

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ConnectionTimeout parses Linda's optional timeout query parameter, in
// milliseconds. The default is one second. Drivers must remove this parameter
// before forwarding a URL to clients that treat unknown parameters as settings.
// Other query parameters belong to the driver and are not parsed here: their
// syntax may follow URI rules rather than form-query encoding.
func ConnectionTimeout(u *url.URL) (time.Duration, error) {
	var values []string
	for _, pair := range strings.Split(u.RawQuery, "&") {
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			return 0, fmt.Errorf("invalid connection query: %w", err)
		}
		if key != "timeout" {
			continue
		}
		value, err := url.QueryUnescape(rawValue)
		if err != nil {
			return 0, fmt.Errorf("invalid connection timeout: %w", err)
		}
		values = append(values, value)
	}
	if len(values) == 0 {
		return time.Second, nil
	}
	if len(values) != 1 {
		return 0, errors.New("timeout must be specified once")
	}
	milliseconds, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil || milliseconds <= 0 || milliseconds > int64((1<<63-1)/time.Millisecond) {
		return 0, errors.New("timeout must be a positive number of milliseconds within time.Duration range")
	}
	return time.Duration(milliseconds) * time.Millisecond, nil
}
