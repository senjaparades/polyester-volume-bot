package main

// scanner_overview.go: bagian dari scanner_overview.go polyester-bot yang dibutuhkan
// scanner_simple.go. Disalin dari kode yang sudah dipakai bot.
// Dibuang: liveInclude, liveSelect, scanPairs, pairScore (tidak dipakai bot slot).
//
// Bergantung pada helper di helpers.go: env, envF, f, logErr, withReqTimeout.

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
)

// maxOverviewPages membatasi jumlah halaman. Dengan 200 per halaman, batas ini 4.000 pair.
const maxOverviewPages = 20

// overviewRow: ringkasan 24 jam per pair.
type overviewRow struct {
	Symbol     string
	Change24   float64 // bps, dari Change24hBps
	Vol24USD   float64 // skala belum diverifikasi; dipakai untuk ranking saja
	IndexPrice float64 // harga index resmi MM (0 kalau server tidak mengirim)
}

var (
	overviewMu    sync.Mutex
	overviewCache map[string]overviewRow
	overviewAt    time.Time
)

// fetchOverview membaca semua halaman MarketOverview.List dan mengindeksnya per Symbol.
// Hasil di-cache selama OVERVIEW_CACHE (default 60s). Hasil yang terpotong oleh
// pembatalan ctx TIDAK di-cache.
func fetchOverview(ctx context.Context, c *polyester.Client) (map[string]overviewRow, error) {
	ttl, err := time.ParseDuration(env("OVERVIEW_CACHE", "60s"))
	if err != nil {
		ttl = 60 * time.Second
	}

	overviewMu.Lock()
	defer overviewMu.Unlock()
	if overviewCache != nil && time.Since(overviewAt) < ttl {
		return overviewCache, nil
	}

	out := map[string]overviewRow{}
	token := ""
	complete := false

	for page := 0; page < maxOverviewPages; page++ {
		if err := ctx.Err(); err != nil {
			return nil, err // jangan cache hasil parsial
		}

		kctx, kcancel := withReqTimeout(ctx, 5*time.Second)
		// Sesuaikan argumen `token` dengan signature asli `c.MarketOverview.List` di SDK.
		res, lerr := c.MarketOverview.List(kctx, nil, 200, "", false, token)
		kcancel()
		if lerr != nil {
			return nil, lerr
		}

		for _, m := range res.Markets {
			vol := 0.0
			if m.Volume24HUsdScaled != nil {
				vol = f(*m.Volume24HUsdScaled)
			}
			idx := 0.0
			if v, err := strconv.ParseFloat(m.IndexPrice.Format(), 64); err == nil && v > 0 {
				idx = v
			}
			out[m.Symbol] = overviewRow{
				Symbol:     m.Symbol,
				Change24:   float64(m.Change24hBps),
				Vol24USD:   vol,
				IndexPrice: idx,
			}
		}

		if res.NextPageToken == "" || res.NextPageToken == token {
			complete = true
			break
		}
		token = res.NextPageToken
	}

	if !complete {
		log.Printf("[*] overview: lebih dari %d halaman, daftar dipotong di %d pair", maxOverviewPages, len(out))
	}
	overviewCache, overviewAt = out, time.Now()
	return out, nil
}

// indexPriceFor mengembalikan harga index resmi MM untuk symbol dari cache
// overview (maks 60 detik basi). ok=false kalau symbol tidak ada di cache
// atau server tidak mengirim index price. Dipakai filter index (jangan beli
// di atas index) dan mode dislokasi (beli maker di bawah index).
func indexPriceFor(symbol string) (float64, bool) {
	overviewMu.Lock()
	defer overviewMu.Unlock()
	if overviewCache == nil {
		return 0, false
	}
	r, ok := overviewCache[symbol]
	if !ok || r.IndexPrice <= 0 {
		return 0, false
	}
	return r.IndexPrice, true
}

var stableBases = map[string]bool{"USDC": true, "USDT": true, "DAI": true, "FDUSD": true}

// eligibleSym: filter dasar yang tidak bergantung pada ranking.
func eligibleSym(sym string, r overviewRow, quote string, maxPump float64) bool {
	if !strings.HasSuffix(sym, "-"+quote) {
		return false
	}
	if stableBases[strings.TrimSuffix(sym, "-"+quote)] {
		return false
	}
	return r.Change24 <= maxPump
}

func firstN(rs []overviewRow, n int) []overviewRow {
	if n < 0 {
		n = 0
	}
	if n > len(rs) {
		n = len(rs)
	}
	return rs[:n]
}

func fmtRows(rs []overviewRow) string {
	if len(rs) == 0 {
		return "(kosong)"
	}
	parts := make([]string, 0, len(rs))
	for _, r := range rs {
		parts = append(parts, fmt.Sprintf("%s (%+.0f bps, vol %.0f)", r.Symbol, r.Change24, r.Vol24USD))
	}
	return strings.Join(parts, ", ")
}