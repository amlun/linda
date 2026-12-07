package driverutil

import (
	"net/url"
	"testing"
	"time"
)

func TestConnectionTimeout(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  time.Duration
	}{
		{query: "", want: time.Second},
		{query: "timeout=25", want: 25 * time.Millisecond},
		{query: "application_name=worker;dispatch&options=-c%20statement_timeout%3D4000", want: time.Second},
		{query: "application_name=worker;dispatch&time%6fut=25&sslmode=disable", want: 25 * time.Millisecond},
	} {
		t.Run(tc.query, func(t *testing.T) {
			got, err := ConnectionTimeout(&url.URL{RawQuery: tc.query})
			if err != nil || got != tc.want {
				t.Fatalf("ConnectionTimeout = %s, %v; want %s", got, err, tc.want)
			}
		})
	}
}

func TestConnectionTimeoutRejectsInvalidOption(t *testing.T) {
	for _, query := range []string{
		"timeout=", "timeout=0", "timeout=-1", "timeout=no", "timeout=%zz",
		"timeout=9223372036854775807", "timeout=1&time%6fut=2", "time%zzout=1",
	} {
		t.Run(query, func(t *testing.T) {
			if _, err := ConnectionTimeout(&url.URL{RawQuery: query}); err == nil {
				t.Fatal("invalid timeout accepted")
			}
		})
	}
}
