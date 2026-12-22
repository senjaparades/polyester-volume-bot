package main

import (
	"testing"

	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// Gate A — net edge (2026-12-10): floor - fee maker beli - fee maker jual TP.
// Angka desain: floor 12 - 3 - 3 = 6 bps lolos; floor downtrend 8 - 3 - 3 = 2 bps
// pas ambang, lolos; kalau fee maker naik ke 4, floor downtrend jadi 0 (ditolak).
func TestNetEdgeBps(t *testing.T) {
	cases := []struct {
		floor, fee, want float64
	}{
		{12, 3, 6},  // normal, VIP 5
		{8, 3, 2},   // downtrend, VIP 5 — pas ambang
		{8, 4, 0},   // downtrend kalau fee naik ke VIP 4 — nol
		{12, 4, 4},  // normal, fee VIP 4
		{12, 0, 12}, // tanpa fee
		{8, 8, -8},  // fee setara floor — negatif
	}
	for _, c := range cases {
		if got := netEdgeBps(c.floor, c.fee); got != c.want {
			t.Errorf("netEdgeBps(%.2f, %.2f) = %.2f, want %.2f", c.floor, c.fee, got, c.want)
		}
	}
}

// Gate B — depth check (2026-12-10): notional top-3 ask = jumlah qty x price
// tiga level ask terbaik.
func TestTopNotional(t *testing.T) {
	lvl := func(price int64, qty int64) models.OrderbookLevel {
		return models.OrderbookLevel{
			Price: models.MustPriceTicks(price),
			Qty:   models.MustQtyScaled(qty).WithScale(6),
		}
	}
	// Harga: 100, 101, 102, 103 (ticks skala 9). Qty: 2, 3, 1, 5 (skala 6).
	levels := []models.OrderbookLevel{
		lvl(100_000_000_000, 2_000_000),
		lvl(101_000_000_000, 3_000_000),
		lvl(102_000_000_000, 1_000_000),
		lvl(103_000_000_000, 5_000_000),
	}
	cases := []struct {
		n    int
		want float64
	}{
		{3, 605},   // 100*2 + 101*3 + 102*1
		{2, 503},   // 100*2 + 101*3
		{1, 200},   // 100*2
		{10, 1120}, // lebih dari jumlah level: semua (605 + 103*5)
		{0, 0},
	}
	for _, c := range cases {
		if got := topNotional(levels, c.n); got != c.want {
			t.Errorf("topNotional(levels, %d) = %v, want %v", c.n, got, c.want)
		}
	}
	if got := topNotional(nil, 3); got != 0 {
		t.Errorf("topNotional(nil, 3) = %v, want 0", got)
	}
}
