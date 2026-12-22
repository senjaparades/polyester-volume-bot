package main

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// freeQuoteFromBalance harus memakai Available, bukan Trading total.
// Regresi 2026-12-17: USDT trading=1289.63 reserved=983.99
// available=305.65 tanpa open BUY; slot bebas mencoba beli ~981 dan
// gagal "Insufficient funds" 70x/15 menit. Available kosong harus
// ditandai supaya pemanggil memakai fallback Trading - open BUY.
func TestFreeQuoteFromBalance(t *testing.T) {
	cases := []struct {
		name         string
		b            models.AssetBalance
		want         float64
		hasAvailable bool
	}{
		{"reserved tanpa open order", models.AssetBalance{Trading: "1289632770976474003000", Reserved: "983986694691000000000", Available: "305646076285474003000"}, 305.646076285474, true},
		{"terkunci penuh", models.AssetBalance{Trading: "100000000000000000000", Reserved: "100000000000000000000", Available: "0"}, 0, true},
		{"available kosong fallback trading", models.AssetBalance{Trading: "2500000000000000000"}, 2.5, false},
	}
	for _, tc := range cases {
		got, hasAvailable, err := freeQuoteFromBalance(tc.b)
		if err != nil {
			t.Fatalf("%s: err %v", tc.name, err)
		}
		if hasAvailable != tc.hasAvailable {
			t.Fatalf("%s: hasAvailable=%v, mau %v", tc.name, hasAvailable, tc.hasAvailable)
		}
		if diff := got - tc.want; diff > 1e-9 || diff < -1e-9 {
			t.Fatalf("%s: dapat %v, mau %v", tc.name, got, tc.want)
		}
	}
}
