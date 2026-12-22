package main

import "testing"

func TestCreditSufficient(t *testing.T) {
	cases := []struct {
		name          string
		before, after float64
		filled        float64
		want          bool
	}{
		{"kredit penuh", 0.003453, 0.704847, 0.701394, true},
		{"fee maker dari base", 0, 0.701184, 0.701394, true},
		{"ghost-fill ETH 2026-12-17", 0.003453, 0.003453, 0.701394, false},
		{"kredit separuh", 0, 0.35, 0.701394, false},
		{"fill nol", 1, 1, 0, true},
	}
	for _, tc := range cases {
		if got := creditSufficient(tc.before, tc.after, tc.filled); got != tc.want {
			t.Errorf("%s: creditSufficient(%v,%v,%v)=%v, mau %v",
				tc.name, tc.before, tc.after, tc.filled, got, tc.want)
		}
	}
}

func TestCreditSufficientFree(t *testing.T) {
	cases := []struct {
		name                                 string
		before, beforeSell, after, afterSell float64
		filled                               float64
		want                                 bool
	}{
		// BONK 2026-12-17 10:18 UTC: sell lama 12.287.414 terisi bersamaan
		// buy baru 6.254.134 terkredit penuh; saldo total turun tetapi
		// saldo bebas naik penuh, bukan ghost-fill.
		{"sell lama terisi bersamaan buy baru", 12287414, 12287414, 6254134, 0, 6254134, true},
		{"ghost-fill dengan sell lama masih terbuka", 12287414, 12287414, 12287414, 12287414, 6254134, false},
		{"ghost-fill sell lama terisi", 12287414, 12287414, 0, 0, 6254134, false},
		{"kredit penuh tanpa sell lama", 0.003453, 0, 0.704847, 0, 0.701394, true},
		{"ghost-fill ETH tanpa sell lama", 0.003453, 0, 0.003453, 0, 0.701394, false},
	}
	for _, tc := range cases {
		if got := creditSufficientFree(tc.before, tc.beforeSell, tc.after, tc.afterSell, tc.filled); got != tc.want {
			t.Errorf("%s: creditSufficientFree(%v,%v,%v,%v,%v)=%v, mau %v",
				tc.name, tc.before, tc.beforeSell, tc.after, tc.afterSell, tc.filled, got, tc.want)
		}
	}
}

func TestPairBlacklistNextFree(t *testing.T) {
	blacklistPair("ETH-USDT", "uji")
	defer func() {
		slotsMu.Lock()
		delete(pairBlacklist, "ETH-USDT")
		slotsMu.Unlock()
	}()
	if !isPairBlacklisted("ETH-USDT") {
		t.Fatal("ETH-USDT harus ter-blacklist")
	}
	pick, ok := nextFree([]string{"ETH-USDT", "BTC-USDT"})
	if !ok || pick != "BTC-USDT" {
		t.Fatalf("nextFree=%q,%v mau BTC-USDT,true", pick, ok)
	}
	if _, ok := nextFree([]string{"ETH-USDT"}); ok {
		t.Fatal("nextFree tidak boleh memilih pair blacklist")
	}
}
