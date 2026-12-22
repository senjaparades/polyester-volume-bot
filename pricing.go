package main

// pricing.go: pengaturan offset harga beli/jual agar mudah diubah tanpa menyentuh orders.go.
//
// BUY_OFFSET_BPS  : offset beli di bawah best bid (dalam basis poin, 1 bps = 0.01% = 0.0001).
//                   Contoh: "1.5" -> harga beli turun ~1.5 bps (0.015%) dari best bid.
// SELL_OFFSET_BPS : offset jual di atas best ask (dalam basis poin, 1 bps = 0.01% = 0.0001).
//                   Contoh: "2.5" -> harga jual naik ~2.5 bps (0.025%) dari best ask.

import (
	"math"
	"strconv"
	"strings"
	"time"
)

const (
	defaultBuyOffsetBps  = "0" // "0" = tepat di best bid (perilaku awal)
	defaultSellOffsetBps = "0" // "0" = tepat di best ask (perilaku awal)
)

func buyOffsetBps() float64 {
	v := envF("BUY_OFFSET_BPS", defaultBuyOffsetBps)
	if v < 0 {
		return 0
	}
	return v
}

func sellOffsetBps() float64 {
	v := envF("SELL_OFFSET_BPS", defaultSellOffsetBps)
	if v < 0 {
		return 0
	}
	return v
}

// minProfitBps: profit minimum per siklus dalam basis poin (1 bps = 0.01%).
// Harga jual tidak pernah di bawah harga beli * (1 + minProfitBps/10000).
// HARUS di atas total fee per siklus (maker 0.03% x 2 fill = 6 bps di VIP 5),
// kalau tidak setiap siklus rugi bersih walau spread-nya positif.
// Env MIN_PROFIT_BPS, default "12" (6 bps fee + 6 bps laba bersih).
func minProfitBps() float64 {
	v := envF("MIN_PROFIT_BPS", "12")
	if v < 0 {
		return 0
	}
	return v
}

// floorPriceStr menghitung harga jual minimum dari harga beli:
// buyPx * (1 + minProfitBps/10000), dibulatkan KE ATAS ke jumlah desimal
// harga beli, dan selalu minimal satu tick di atas harga beli.
// Pembulatan ke atas itu penting: FormatFloat ke nearest pernah menghapus
// floor-nya total — mis. LTC beli @40.5 (1 desimal): floor 40.5486 jadi
// "40.5" = sama dengan harga beli (0 bps, bukan 12 bps), lalu order jual
// ditolak post_only_cross dan retry-nya terjual @40.51 (+2,5 bps gross,
// MINUS ~5,5 bps bersih setelah fee 8 bps). BONK kena varian ringannya:
// beli @0.000002065, floor tercetak 0.000002067 (+9,7 bps, bukan 12 bps).
// Mengembalikan "" kalau buyPx tidak valid atau minProfit <= 0.
// floorPriceBps menghitung harga jual minimum dari harga beli dengan
// margin bps yang diberikan (buyPx * (1 + bps/10000)), dibulatkan ke atas
// dan minimal satu tick di atas harga beli. Dipakai floorPriceStr (profit)
// dan stagedFloorPx (break-even).
func floorPriceBps(buyPx string, bps float64) string {
	if bps <= 0 {
		return ""
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(buyPx), 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return ""
	}
	floor := val * (1.0 + bps/10000.0)
	dec := priceDecimals(buyPx)
	if dec > 12 {
		dec = 12
	}
	if dec < 0 {
		dec = 0
	}
	// Bulatkan ke atas (bukan ke nearest) supaya floor tidak pernah jatuh
	// di bawah target profit; lalu pastikan minimal satu tick di atas beli.
	scale := math.Pow(10, float64(dec))
	floored := math.Ceil(floor*scale-1e-9) / scale
	if floored <= val {
		floored = val + 1/scale
	}
	return strconv.FormatFloat(floored, 'f', dec, 64)
}

func floorPriceStr(buyPx string) string {
	return floorPriceBps(buyPx, minProfitBps())
}

// floorPriceBpsTick sama seperti floorPriceBps, tapi pembulatan ke atas
// memakai tick_size resmi pair dari katalog, bukan jumlah desimal string
// harga beli. Bug lama (2026-12-14): harga beli tanpa desimal, mis. SOL
// beli @58, dibulatkan ke 0 desimal sehingga floor 12 bps (58,0696) jadi
// "59" (+172 bps) dan slot ketahan sampai timeout/stop-loss. Dengan tick
// SOL 0,01 floor-nya 58,07. Tick tidak valid -> jatuh ke floorPriceBps.
func floorPriceBpsTick(buyPx string, bps float64, tickStr string) string {
	tick, err := strconv.ParseFloat(strings.TrimSpace(tickStr), 64)
	if err != nil || tick <= 0 || math.IsNaN(tick) || math.IsInf(tick, 0) {
		return floorPriceBps(buyPx, bps)
	}
	if bps <= 0 {
		return ""
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(buyPx), 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return ""
	}
	floor := val * (1.0 + bps/10000.0)
	floored := math.Ceil(floor/tick-1e-9) * tick
	if floored <= val {
		floored = val + tick
	}
	dec := priceDecimals(strings.TrimSpace(tickStr))
	if dec > 12 {
		dec = 12
	}
	return strconv.FormatFloat(floored, 'f', dec, 64)
}

// stagedFloorPx menghitung floor jual bertahap (jual bertahap, 2026-12-03):
//   - 0..SELL_PROFIT_MIN menit: floor profit (profitFloorBps — ADAPTIF, P5:
//     8 bps saat BTC downtrend kuat 1 jam, MIN_PROFIT_BPS/12 bps saat
//     netral/naik) — coba raih laba dulu.
//   - SELL_PROFIT_MIN..SELL_TIMEOUT_MIN menit: floor break-even
//     (SELL_BREAKEVEN_BPS, default 8 bps = fee maker 4+4) — jual di titik
//     impas, modal bebas, rugi ~0. Jauh lebih gampang tercapai daripada +12.
//   - Lewat SELL_TIMEOUT_MIN: "" (pemanggil jual pasar via deadline).
// profitFloorBps dibaca SEKALI saat posisi dibuat (adaptiveProfitFloorBps di
// runSlot) lalu diteruskan ke sini, supaya floor posisi tidak berubah di
// tengah jalan kalau rezim pasar berbalik. <= 0 berarti pakai MIN_PROFIT_BPS.
func stagedFloorPx(buyPx string, elapsed time.Duration, profitFloorBps float64) string {
	if elapsed < time.Duration(sellProfitMin())*time.Minute {
		if profitFloorBps <= 0 {
			profitFloorBps = minProfitBps()
		}
		return floorPriceBps(buyPx, profitFloorBps)
	}
	return floorPriceBps(buyPx, sellBreakevenBps())
}

// stagedFloorPxTick = stagedFloorPx dengan pembulatan tick_size katalog.
func stagedFloorPxTick(buyPx string, elapsed time.Duration, profitFloorBps float64, tickStr string) string {
	if elapsed < time.Duration(sellProfitMin())*time.Minute {
		if profitFloorBps <= 0 {
			profitFloorBps = minProfitBps()
		}
		return floorPriceBpsTick(buyPx, profitFloorBps, tickStr)
	}
	return floorPriceBpsTick(buyPx, sellBreakevenBps(), tickStr)
}

// targetSellPrice menghitung harga jual: max(ask + sellOffset, floor).
// floor adalah harga minimum (dari harga beli + profit minimum); kalau floor
// lebih tinggi dari harga pasar, order dipasang di floor dan TIDAK di-reprice
// ke bawah — menunggu harga kembali naik.
func targetSellPrice(bid, ask, floorPx string) string {
	px := targetOrderPrice("sell", bid, ask)
	if floorPx == "" {
		return px
	}
	pxF, err1 := strconv.ParseFloat(px, 64)
	flF, err2 := strconv.ParseFloat(floorPx, 64)
	if err1 != nil || err2 != nil || flF <= 0 {
		return px
	}
	if flF > pxF {
		return floorPx
	}
	return px
}

// priceDecimals menghitung jumlah angka di belakang koma pada string harga referensi.
func priceDecimals(raw string) int {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '.'); idx >= 0 {
		return len(s) - idx - 1
	}
	return 0
}

// targetOrderPrice menghitung harga limit post-only berdasarkan sisi ("buy" atau "sell")
// dan harga referensi orderbook (bid/ask).
func targetOrderPrice(side, bid, ask string) string {
	if side == "sell" {
		bps := sellOffsetBps()
		if bps <= 0 {
			return ask
		}
		return applyBps(ask, +bps)
	}

	bps := buyOffsetBps()
	if bps <= 0 {
		return bid
	}
	return applyBps(bid, -bps)
}

// applyBps menggeser harga sebesar `bps` basis poin (negatif = turun, positif = naik)
// dengan mempertahankan jumlah desimal seperti harga acuan.
func applyBps(base string, bps float64) string {
	val, err := strconv.ParseFloat(strings.TrimSpace(base), 64)
	if err != nil || val <= 0 || math.IsNaN(val) || math.IsInf(val, 0) {
		return base
	}

	factor := 1.0 + (bps / 10000.0)
	if factor <= 0 {
		return base
	}

	adj := val * factor
	if adj <= 0 || math.IsNaN(adj) || math.IsInf(adj, 0) {
		return base
	}

	dec := priceDecimals(base)
	if dec > 12 {
		dec = 12
	}
	if dec < 0 {
		dec = 0
	}
	return strconv.FormatFloat(adj, 'f', dec, 64)
}