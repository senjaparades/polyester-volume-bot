package main

// breaker.go: circuit breaker ghost-fill (2026-12-17).
//
// Latar: buy ETH-USDT berstatus filled 4x tetapi saldo ETH tidak bertambah
// dan USDT terkunci Reserved tanpa open order (settlement delay ETH/USDT
// testnet, diakui tim Polyester). Bot sempat membeli ETH lagi sesudah
// ghost-fill pertama karena tidak ada yang menandai pair bermasalah.
//
// Aturan: sesudah buy filled, saldo base harus bertambah >= 95% qty fill
// dalam GHOST_FILL_CHECK_SEC detik (default 30; fee maker dipotong dari
// base hanya ~0,03%, jadi 95% longgar untuk fee/parsial kecil). Bila
// tidak, pair di-blacklist untuk sisa umur proses (tidak dibeli lagi,
// termasuk jalur dip-buy/dislokasi karena nextFree melewatinya), posisi
// dicatat yatim supaya relist menjualnya bila settlement akhirnya masuk,
// dan kejadian dicatat keras di log untuk health monitor/DWI.

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
)

var pairBlacklist = map[string]string{}

// blacklistPair menandai pair tidak boleh dibeli lagi pada proses ini.
func blacklistPair(symbol, reason string) {
	slotsMu.Lock()
	pairBlacklist[symbol] = reason
	slotsMu.Unlock()
	log.Printf("[%s] CIRCUIT BREAKER: pair di-blacklist, buy dihentikan: %s", symbol, reason)
}

func isPairBlacklisted(symbol string) bool {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	_, ok := pairBlacklist[symbol]
	return ok
}

// ghostFillCheckSec: batas tunggu kredit saldo sesudah buy filled.
func ghostFillCheckSec() float64 {
	v := envF("GHOST_FILL_CHECK_SEC", "30")
	if v < 0 {
		return 0
	}
	return v
}

// creditSufficient: kenaikan saldo base cukup untuk qty fill?
// Ambang 95% memberi ruang fee maker dari base dan pembulatan step.
func creditSufficient(before, after, filled float64) bool {
	if filled <= 0 {
		return true
	}
	return after-before >= filled*0.95
}

// creditSufficientFree membandingkan saldo base BEBAS (saldo dikurangi qty
// sell terbuka) sebelum dan sesudah buy. Perlu karena sell posisi lama
// pair yang sama bisa terisi bersamaan dengan buy baru (mis. sesudah
// restart bot membeli pair yang sell lamanya masih terbuka): saldo total
// tampak turun walau kredit buy masuk penuh, dan perbandingan saldo total
// memicu blacklist palsu (BONK 2026-12-17 10:18 UTC: baseline 12.287.414
// sell lama terisi, buy baru 6.254.134 terkredit, saldo akhir 6.254.134).
func creditSufficientFree(before, beforeSell, after, afterSell, filled float64) bool {
	return creditSufficient(before-beforeSell, after-afterSell, filled)
}

// openSellLeavesQty: total leaves qty order sell terbuka untuk simbol.
// Dipakai baseline dan cek kredit breaker (lihat creditSufficientFree).
func openSellLeavesQty(ctx context.Context, client *polyester.Client, symbol string) (float64, error) {
	octx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	orders, err := client.Orders.ListOpen(octx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		return 0, err
	}
	total := 0.0
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s == nil || *s != symbol {
			continue
		}
		qtyStr, qerr := o.LeavesQty.Format()
		if qerr != nil {
			continue
		}
		if qty, perr := strconv.ParseFloat(strings.TrimSpace(qtyStr), 64); perr == nil && qty > 0 {
			total += qty
		}
	}
	return total, nil
}

// verifyBuyCredit menunggu saldo base bebas bertambah sesuai qty fill.
// before/beforeSell < 0 berarti baseline gagal dibaca: tidak bisa
// membuktikan ghost-fill, jadi loloskan (perilaku lama) dan catat.
// Mengembalikan false hanya bila terbukti saldo bebas tidak bertambah;
// bacaan sell terbuka yang gagal terus sampai tenggat juga diloloskan
// (tidak terbukti), bukan di-blacklist.
func verifyBuyCredit(ctx context.Context, client *polyester.Client, symbol string, before, beforeSell, filled float64) bool {
	if before < 0 || beforeSell < 0 || filled <= 0 {
		if before < 0 || beforeSell < 0 {
			log.Printf("[%s] circuit breaker: baseline saldo gagal dibaca, cek kredit dilewati", symbol)
		}
		return true
	}
	deadline := time.Now().Add(time.Duration(ghostFillCheckSec()) * time.Second)
	after, afterSell := before, beforeSell
	proven := false
	for {
		v, err := baseBalance(ctx, client, symbol)
		sv, serr := openSellLeavesQty(ctx, client, symbol)
		if err == nil && serr == nil {
			after, afterSell, proven = v, sv, true
			if creditSufficientFree(before, beforeSell, after, afterSell, filled) {
				return true
			}
		}
		if time.Now().After(deadline) {
			break
		}
		sleepCtx(ctx, 2*time.Second)
		if ctx.Err() != nil {
			return true
		}
	}
	if !proven {
		log.Printf("[%s] circuit breaker: bacaan saldo/sell terbuka gagal terus, cek kredit dilewati", symbol)
		return true
	}
	log.Printf("[%s] CIRCUIT BREAKER GHOST-FILL: buy filled %.6f tetapi saldo base bebas hanya %.6f -> %.6f (saldo %.6f -> %.6f, sell terbuka %.6f -> %.6f) dalam %.0f detik",
		symbol, filled, before-beforeSell, after-afterSell, before, after, beforeSell, afterSell, ghostFillCheckSec())
	return false
}
