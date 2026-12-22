package main

import (
	"errors"
	"math/big"
	"testing"
)

func mustRat(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, err := parseRat(s)
	if err != nil {
		t.Fatalf("parseRat(%q): %v", s, err)
	}
	return r
}

func TestSnapDownUp(t *testing.T) {
	step := mustRat(t, "0.001")
	if got := fmtRat(snapDown(mustRat(t, "2520.066485"), step), 6); got != "2520.066" {
		t.Errorf("snapDown TRX: got %s, want 2520.066", got)
	}
	if got := fmtRat(snapUp(mustRat(t, "0.0004"), step), 6); got != "0.001" {
		t.Errorf("snapUp: got %s, want 0.001", got)
	}
	if got := fmtRat(snapDown(mustRat(t, "13.1461"), mustRat(t, "0.01")), 2); got != "13.14" {
		t.Errorf("snapDown HYPE: got %s, want 13.14", got)
	}
	// Nilai pas di step tidak berubah.
	if got := fmtRat(snapDown(mustRat(t, "2.5"), mustRat(t, "0.5")), 1); got != "2.5" {
		t.Errorf("snapDown exact: got %s, want 2.5", got)
	}
}

func TestFmtRat(t *testing.T) {
	if got := fmtRat(mustRat(t, "2520.066485"), 6); got != "2520.066485" {
		t.Errorf("fmtRat: got %s", got)
	}
	if got := fmtRat(mustRat(t, "100.00"), 2); got != "100" {
		t.Errorf("fmtRat trim: got %s, want 100", got)
	}
	if got := fmtRat(nil, 2); got != "0" {
		t.Errorf("fmtRat nil: got %s", got)
	}
}

func TestIsPolicyError(t *testing.T) {
	if !isPolicyError(errors.New("PERMISSION_DENIED: policy forbids symbol")) {
		t.Error("PERMISSION_DENIED harus dikenali sebagai policy error")
	}
	if !isPolicyError(errors.New("forbidden: not allowed")) {
		t.Error("forbidden harus dikenali sebagai policy error")
	}
	if isPolicyError(errors.New("deadline_exceeded")) {
		t.Error("deadline_exceeded bukan policy error")
	}
	if isPolicyError(nil) {
		t.Error("nil bukan policy error")
	}
}

func TestProtectedAssets(t *testing.T) {
	for _, a := range []string{"BTC", "SOL", "ETH", "XRP", "BONK", "USDT"} {
		if !protectedAssets[a] {
			t.Errorf("%s harus protected", a)
		}
	}
	for _, a := range []string{"TRX", "HYPE", "XAUT", "ZEC", "AVAX"} {
		if protectedAssets[a] {
			t.Errorf("%s tidak boleh protected", a)
		}
	}
}
