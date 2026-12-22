package main

import (
	"errors"
	"testing"
)

// isForbiddenErr: blokir 403 Cloudflare harus dikenali supaya polling
// order dan retry jual backoff panjang, bukan menghantam API ratusan
// kali per menit dan menjaga blokir tetap hidup (2026-12-20).
func TestIsForbiddenErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"403 katalog", errors.New("catalog hydration failed: spot config request failed: 403 Forbidden"), true},
		{"403 baca order", errors.New("baca order abc: 403 Forbidden"), true},
		{"permission denied websocket", errors.New("websocket order: izin ditolak (permission_denied)"), true},
		{"timeout bukan 403", errors.New("baca order abc: deadline_exceeded: context deadline exceeded"), false},
		{"insufficient bukan 403", errors.New("pasang sell POL-USDT: Insufficient funds."), false},
		{"cancel-only bukan 403", errors.New("Pair is in cancel-only mode"), false},
	}
	for _, tc := range cases {
		if got := isForbiddenErr(tc.err); got != tc.want {
			t.Errorf("%s: isForbiddenErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCatalogForbiddenBackoff(t *testing.T) {
	want := map[int]int{0: 60, 1: 60, 2: 120, 3: 240, 4: 300, 60: 300}
	for attempt, secs := range want {
		if got := catalogForbiddenBackoff(attempt); got.Seconds() != float64(secs) {
			t.Errorf("attempt %d: got %v, want %ds", attempt, got, secs)
		}
	}
}
