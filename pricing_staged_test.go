package main

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// Uji floor bertahap (jual bertahap): profit 12 bps (0-10 mnt) lalu
// break-even 8 bps (10-20 mnt). Stop-loss -50 bps.
// Floor tahap 1 adaptif (P5): posisi yang dibuat saat downtrend memakai 8 bps.
func TestStagedFloor(t *testing.T) {
	os.Setenv("MIN_PROFIT_BPS", "12")
	os.Setenv("SELL_PROFIT_MIN", "10")
	os.Setenv("SELL_BREAKEVEN_BPS", "8")
	os.Setenv("SELL_STOPLOSS_BPS", "50")
	buy := "100.00"
	// Tahap 1 (0-10 mnt): floor 12 bps -> 100.12 (12 bps = 0.12% dari 100).
	for _, el := range []time.Duration{0, 5 * time.Minute, 9*time.Minute + 59*time.Second} {
		f := stagedFloorPx(buy, el, 12)
		fv, _ := strconv.ParseFloat(f, 64)
		if fv < 100.11 || fv > 100.13 {
			t.Errorf("elapsed %v: floor=%s, mau ~100.12 (12 bps)", el, f)
		}
	}
	// Tahap 1 saat downtrend (P5): floor 8 bps -> 100.08.
	f8 := stagedFloorPx(buy, 0, 8)
	f8v, _ := strconv.ParseFloat(f8, 64)
	if f8v < 100.07 || f8v > 100.09 {
		t.Errorf("floor downtrend 8 bps: floor=%s, mau ~100.08", f8)
	}
	// Tahap 2 (10-20 mnt): floor break-even 8 bps -> 100.08 (8 bps = 0.08%).
	for _, el := range []time.Duration{10 * time.Minute, 15 * time.Minute, 19 * time.Minute} {
		f := stagedFloorPx(buy, el, 12)
		fv, _ := strconv.ParseFloat(f, 64)
		if fv < 100.07 || fv > 100.09 {
			t.Errorf("elapsed %v: floor=%s, mau ~100.08 (8 bps)", el, f)
		}
	}
	// Tanpa harga beli -> tanpa floor (yatim).
	if f := stagedFloorPx("", 0, 12); f != "" {
		t.Errorf("buyPx kosong: floor=%q, mau \"\"", f)
	}
}

func TestStopLossHit(t *testing.T) {
	os.Setenv("SELL_STOPLOSS_BPS", "50")
	// bid 99.40 = -60 bps -> kena stop-loss.
	if !stopLossHit("100.00", "99.40") {
		t.Error("bid 99.40 (-60 bps) harus kena stop-loss")
	}
	// bid 99.60 = -40 bps -> belum kena.
	if stopLossHit("100.00", "99.60") {
		t.Error("bid 99.60 (-40 bps) belum boleh kena stop-loss")
	}
	// bid 99.50 = tepat -50 bps -> belum kena (harus LEBIH dari 50).
	if stopLossHit("100.00", "99.50") {
		t.Error("bid 99.50 (tepat -50 bps) belum boleh kena stop-loss")
	}
	// bid di atas beli -> tidak kena.
	if stopLossHit("100.00", "101.00") {
		t.Error("bid di atas beli tidak boleh kena stop-loss")
	}
	// Input tidak valid -> false (aman).
	if stopLossHit("", "99.00") || stopLossHit("100.00", "") {
		t.Error("input tidak valid harus false")
	}
}

// Uji ambang fallback 5 menit P5 (tahan feed mati): default -50 bps,
// env SELL_DOWNTREND_BTC_5M_BPS menimpa default.
func TestDowntrendBtc5mBps(t *testing.T) {
	os.Unsetenv("SELL_DOWNTREND_BTC_5M_BPS")
	if v := downtrendBtc5mBps(); v != -50 {
		t.Errorf("default ambang fallback 5m: %.2f, mau -50", v)
	}
	os.Setenv("SELL_DOWNTREND_BTC_5M_BPS", "-30")
	if v := downtrendBtc5mBps(); v != -30 {
		t.Errorf("env -30: ambang fallback 5m %.2f, mau -30", v)
	}
	os.Unsetenv("SELL_DOWNTREND_BTC_5M_BPS")
}
