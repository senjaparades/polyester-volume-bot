package main

import (
	"errors"
	"testing"
)

// isCancelOnlyErr: pair cancel-only harus dikenali supaya sellWithRetry
// langsung menyerah (relist yatim mencoba lagi berkala), bukan mengulang
// tiap beberapa detik sampai deadline.
func TestIsCancelOnlyErr(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"cancel-only USDC", errors.New("pasang sell USDC-USDT: Pair is in cancel-only mode; only cancellations are allowed."), true},
		{"kapital lain", errors.New("PAIR IS IN CANCEL-ONLY MODE"), true},
		{"insufficient funds bukan cancel-only", errors.New("pasang sell POL-USDT: Insufficient funds."), false},
		{"timeout bukan cancel-only", errors.New("baca order abc: deadline_exceeded: context deadline exceeded"), false},
		{"below minimum bukan cancel-only", errors.New("quantity is below the pair minimum"), false},
	}
	for _, tc := range cases {
		if got := isCancelOnlyErr(tc.err); got != tc.want {
			t.Errorf("%s: isCancelOnlyErr() = %v, want %v", tc.name, got, tc.want)
		}
	}
}
