package main

import (
	"errors"
	"testing"
)

func TestIsPostOnlyCross(t *testing.T) {
	if !isPostOnlyCrossErr(errors.New("pasang buy BONK-USDT: post_only_cross")) {
		t.Error("post_only_cross harus dikenali dari error")
	}
	if isPostOnlyCrossErr(errors.New("insufficient funds")) || isPostOnlyCrossErr(nil) {
		t.Error("error lain tidak boleh dikenali sebagai post_only_cross")
	}
	if !isPostOnlyCrossReason("post_only_cross") || isPostOnlyCrossReason("") {
		t.Error("reject reason post_only_cross harus dikenali")
	}
}

func TestMakerRetryPrice(t *testing.T) {
	cases := []struct{ side, bid, ask, tick, want string }{
		{"buy", "0.000002005", "0.000002010", "0.000000001", "0.000002004"}, // BONK: bid - 1 tick
		{"buy", "60.11", "60.12", "0.01", "60.10"},
		{"sell", "60.11", "60.12", "0.01", "60.13"},
		{"buy", "60.11", "60.12", "", "60.10"},
		{"buy", "abc", "60.12", "0.01", ""},
	}
	for _, tc := range cases {
		if got := makerRetryPrice(tc.side, tc.bid, tc.ask, tc.tick); got != tc.want {
			t.Errorf("makerRetryPrice(%q,%q,%q,%q) = %q, want %q", tc.side, tc.bid, tc.ask, tc.tick, got, tc.want)
		}
	}
}
