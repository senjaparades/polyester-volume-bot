package main

import (
	"errors"
	"testing"
	"time"
)

// isTemporarilyUnavailableErr + restBackoffForErr: error order history
// "temporarily unavailable" (2026-12-20 21:43 UTC, 202 log/90 detik)
// harus backoff REST 15 detik, 403 tetap 30 detik, error lain tetap
// pollEvery. Cek stream di waitUntilTerminalOrTimeout tetap tiap
// pollEvery selama backoff REST (tidak dites di sini, butuh stream).
func TestIsTemporarilyUnavailableErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"order history", errors.New("Order history is temporarily unavailable; retry the request."), true},
		{"service starting", errors.New("The service is starting or temporarily unavailable. Retry later."), true},
		{"kapital", errors.New("TEMPORARILY UNAVAILABLE"), true},
		{"403 bukan", errors.New("baca order abc: 403 Forbidden"), false},
		{"timeout bukan", errors.New("deadline_exceeded: context deadline exceeded"), false},
		{"insufficient bukan", errors.New("Insufficient funds."), false},
	}
	for _, tc := range cases {
		if got := isTemporarilyUnavailableErr(tc.err); got != tc.want {
			t.Errorf("%s: isTemporarilyUnavailableErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRestBackoffForErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want time.Duration
	}{
		{"nil", nil, pollEvery},
		{"order history", errors.New("Order history is temporarily unavailable; retry the request."), 15 * time.Second},
		{"service starting", errors.New("The service is starting or temporarily unavailable. Retry later."), 15 * time.Second},
		{"403 tetap 30s", errors.New("403 Forbidden"), 30 * time.Second},
		{"permission_denied tetap 30s", errors.New("permission_denied"), 30 * time.Second},
		{"timeout tetap pollEvery", errors.New("context deadline exceeded"), pollEvery},
		{"insufficient tetap pollEvery", errors.New("Insufficient funds."), pollEvery},
	}
	for _, tc := range cases {
		if got := restBackoffForErr(tc.err); got != tc.want {
			t.Errorf("%s: restBackoffForErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
