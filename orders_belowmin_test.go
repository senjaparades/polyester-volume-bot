package main

import (
	"errors"
	"testing"
)

// isBelowMinimumErr: error validasi permanen bursa (qty/notional di bawah
// minimum pair) harus dikenali supaya sellWithRetry langsung menyerah,
// bukan mengulang sampai deadline.
func TestIsBelowMinimumErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"qty below minimum", errors.New("pasang sell DOGE-USDT: validation error: order.base_qty_scaled: quantity is below the pair minimum"), true},
		{"notional below minimum", errors.New("pasang sell AVAX-USDT: validation error: order: order notional is below the pair minimum"), true},
		{"kapital lain", errors.New("Quantity Is Below The Pair Minimum"), true},
		{"insufficient funds bukan below-minimum", errors.New("pasang sell POL-USDT: Insufficient funds."), false},
		{"timeout bukan below-minimum", errors.New("baca order abc: deadline_exceeded: context deadline exceeded"), false},
		{"step size bukan below-minimum", errors.New("quantity does not align with the pair step size"), false},
	}
	for _, tc := range cases {
		if got := isBelowMinimumErr(tc.err); got != tc.want {
			t.Errorf("%s: isBelowMinimumErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
