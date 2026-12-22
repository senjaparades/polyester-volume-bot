package main

import "testing"

// Kasus nyata dari bot.log 2026-12-03 (MIN_PROFIT_BPS default 12).
func TestFloorPriceStr(t *testing.T) {
	cases := []struct{ buy, want string }{
		{"40.5", "40.6"},          // LTC 15:23 WIB: dulu "40.5" (floor hilang total)
		{"40.33", "40.38"},        // LTC 14:57 WIB: perilaku lama sudah benar
		{"0.000002065", "0.000002068"}, // BONK: dulu "0.000002067" (+9,7 bps, bukan 12)
		{"61.604", "61.678"},      // HYPE: sudah benar
		{"3651.23", "3655.62"},    // XAUT
		{"56240.04", "56307.53"},  // BTC (56240.04*1.0012 = 56307.528048)
	}
	for _, c := range cases {
		if got := floorPriceStr(c.buy); got != c.want {
			t.Errorf("floorPriceStr(%q) = %q, want %q", c.buy, got, c.want)
		}
	}
}

// Pembulatan tick_size katalog (perbaikan 2026-12-14): harga beli tanpa
// desimal tidak boleh meledakkan floor.
func TestFloorPriceBpsTick(t *testing.T) {
	cases := []struct{ buy, tick, want string }{
		{"58", "0.01", "58.07"},       // SOL: dulu "59" (+172 bps), sekarang +12 bps
		{"40.5", "0.01", "40.55"},     // LTC: 40.5*1.0012=40.5486 -> 40.55
		{"0.000002065", "0.000000001", "0.000002068"}, // BONK tick 1e-9
		{"46982", "0.01", "47038.38"}, // BTC tanpa desimal: 46982*1.0012=47038.3784
		{"58", "", "59"},              // tick tidak diketahui: perilaku lama
		{"58", "abc", "59"},
	}
	for _, c := range cases {
		if got := floorPriceBpsTick(c.buy, 12, c.tick); got != c.want {
			t.Errorf("floorPriceBpsTick(%q, 12, %q) = %q, want %q", c.buy, c.tick, got, c.want)
		}
	}
}
