package main

// screening.go: penyaringan arah sebelum beli — "ini akan naik, ini akan turun".
//
// Lima gerbang, semuanya harus lolos sebelum slot membeli:
//   1. Spread gate: selisih bid-ask harus cukup lebar (>= MIN_SPREAD_BPS, default 0.5 bps)
//      supaya ada ruang buat profit setelah offset.
//   2. Order book imbalance: total qty bid di N level teratas harus lebih besar dari
//      ask (>= MIN_IMBALANCE, default 0.5x). Pembeli agresif -> harga cenderung naik.
//   3. Momentum 5 menit: candle 5m terakhir harus naik (>= MOMENTUM_MIN_BPS, default 0 bps).
//      Pair yang 5 menit terakhir turun pelan tidak dibeli.
//   4. Net edge (gate A, 2026-12-10): floor jual - fee maker x2 >= MIN_NET_EDGE_BPS
//      (default 2 bps), supaya siklus tidak rugi bersih kena fee.
//   5. Depth check (gate B, 2026-12-10): notional top-3 ask >= perSlot x
//      MIN_TOP_DEPTH_FACTOR (default 1.0), supaya tidak beli dari book yang
//      terlalu tipis.
//
// PENGECUALIAN — DIP-BUY (beli saat harga jatuh tiba-tiba di semua pair):
// Kalau sebuah pair jatuh TAJAM dalam 5 menit (momentum <= DIP_MOMENTUM_BPS,
// default -30 bps) DAN pasar secara luas juga jatuh (BTC <= DIP_MARKET_BPS,
// ATAU rata-rata momentum BTC+ETH <= DIP_MARKET_BPS, default -20 bps —
// P1 2026-12-05: dulu harus BTC DAN ETH sama-sama <= ambang, tapi ETH
// sering stabil saat BTC jatuh dalam, mis. BTC -179 bps sementara ETH cuma
// -14 bps, sehingga dip-buy hampir tidak pernah terpicu di penurunan yang
// dipimpin BTC), itu sinyal oversold / panic sell yang biasanya memantul —
// justru waktu baik untuk masuk beli. Dalam mode dip-buy, gerbang momentum
// dilewati dan gerbang imbalance dilonggarkan ke DIP_MIN_IMBALANCE
// (default 0.3) karena saat crash book memang ask-heavy. Floor profit
// minimum (12 bps, atau 8 bps adaptif saat downtrend — lihat P5) tetap
// berlaku di jual, jadi posisi dip-buy pun hanya terjual kalau sudah untung
// bersih.
//
// Data: order book sudah diambil bot tiap siklus (Orderbook.Get, sampai 50 level/sisi,
// tiap level punya Price + Qty). Candle via MarketData.GetCandles timeframe "5m".
// Kalau data candle gagal dibaca, momentum dilewati (fail-open) dan dicatat di log,
// supaya gangguan API sesaat tidak menghentikan trading; dua gerbang lain tetap jalan.

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"sync"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func minSpreadBps() float64 {
	v := envF("MIN_SPREAD_BPS", "0.5")
	if v < 0 {
		return 0
	}
	return v
}

func minImbalance() float64 {
	v := envF("MIN_IMBALANCE", "0.5")
	if v < 0.1 {
		return 0.1
	}
	return v
}

func momentumMinBps() float64 {
	return envF("MOMENTUM_MIN_BPS", "-10")
}

// dipMomentumBps: ambang momentum pair untuk dianggap "jatuh tajam" (dip).
// Env DIP_MOMENTUM_BPS, default "-30" bps (turun 0.30% dalam 5 menit).
func dipMomentumBps() float64 {
	return envF("DIP_MOMENTUM_BPS", "-30")
}

// dipMarketBps: ambang momentum pasar luas untuk mengonfirmasi jatuhnya pasar.
// Env DIP_MARKET_BPS, default "-20" bps. Dipakai isMarketDip: BTC <= ambang
// ATAU rata-rata (BTC+ETH)/2 <= ambang (P1, 2026-12-05).
func dipMarketBps() float64 {
	return envF("DIP_MARKET_BPS", "-20")
}

// dipMinImbalance: ambang imbalance yang dilonggarkan saat mode dip-buy.
// Env DIP_MIN_IMBALANCE, default "0.3".
func dipMinImbalance() float64 {
	v := envF("DIP_MIN_IMBALANCE", "0.3")
	if v < 0.1 {
		return 0.1
	}
	return v
}

// dipBounceMinBps: ambang momentum 1 menit untuk konfirmasi pantulan saat dip-buy.
// Dip-buy hanya jalan kalau candle 1 menit terakhir sudah datar/naik (>= nilai ini),
// tanda jatuhnya mulai berhenti — bukan saat harga masih terjun bebas.
// Env DIP_BOUNCE_MIN_BPS, default "-2" bps.
func dipBounceMinBps() float64 {
	return envF("DIP_BOUNCE_MIN_BPS", "-2")
}

// makerFeeBps / takerFeeBps: fee VIP 5 saat ini (maker 0,03% = 3 bps,
// taker 0,08% = 8 bps). Env MAKER_FEE_BPS / TAKER_FEE_BPS.
// Dipakai gate net-edge (2026-12-10): kalau tier fee berubah, gate ikut
// berubah tanpa ubah kode.
func makerFeeBps() float64 {
	v := envF("MAKER_FEE_BPS", "3")
	if v < 0 {
		return 0
	}
	return v
}

func takerFeeBps() float64 {
	v := envF("TAKER_FEE_BPS", "8")
	if v < 0 {
		return 0
	}
	return v
}

// minNetEdgeBps: edge bersih minimum yang harus tersisa setelah fee
// (gate A, 2026-12-10). Env MIN_NET_EDGE_BPS, default "2" bps.
func minNetEdgeBps() float64 {
	// Mode volume (22 Des 2026, DWI): nilai negatif diizinkan sampai -20 bps
	// karena floor jual 1 bps memang di bawah fee siklus maker 10 bps;
	// gate ini hanya pagar supaya susut per siklus tidak lebih dalam dari
	// yang disetujui. Default tetap 2 bps untuk mode profit.
	v := envF("MIN_NET_EDGE_BPS", "2")
	if v < -20 {
		return -20
	}
	return v
}

// minTopDepthFactor: pengali perSlot untuk gate depth (gate B, 2026-12-10).
// Env MIN_TOP_DEPTH_FACTOR, default "1.0".
func minTopDepthFactor() float64 {
	v := envF("MIN_TOP_DEPTH_FACTOR", "1.0")
	if v < 0 {
		return 0
	}
	return v
}

// netEdgeBps: edge bersih per siklus = floor jual - fee maker beli - fee
// maker jual TP. Profit baru nyata kalau edge ini positif setelah kedua
// fee maker dibayar (fee taker tidak dipakai: bot beli dan jual sebagai
// maker; kalau terpaksa taker, itu sudah ditangani stop-loss / jual pasar).
func netEdgeBps(floorBps, makerFee float64) float64 {
	return floorBps - makerFee - makerFee
}

// topNotional menjumlahkan qty x price untuk n level pertama (level sudah
// terurut: ask menaik / bid menurun). Dipakai gate depth (notional top-3 ask).
func topNotional(levels []models.OrderbookLevel, n int) float64 {
	total := 0.0
	for i := 0; i < n && i < len(levels); i++ {
		// Price.Format() mengembalikan 1 nilai (string); hanya Qty.Format()
		// yang mengembalikan (string, error).
		p := levels[i].Price.Format()
		q, qerr := levels[i].Qty.Format()
		if qerr != nil {
			continue
		}
		pf, perr1 := strconv.ParseFloat(p, 64)
		qf, perr2 := strconv.ParseFloat(q, 64)
		if perr1 == nil && perr2 == nil && pf > 0 && qf > 0 {
			total += pf * qf
		}
	}
	return total
}

// dislocationBps: ambang dislokasi vs index price untuk mode dislokasi.
// Mode dislokasi jalan kalau ask <= index * (1 - dislocationBps/10000),
// artinya book murah vs harga resmi MM. Beli sebagai MAKER (bid di bawah
// index), bukan taker — karena fee taker 8 bps + maker 3 bps = 11 bps sudah
// hampir sebesar ambang 12 bps (nyaris tidak ada laba), sedangkan
// maker+maker = 6 bps, ambang 15 bps memberi net +9 bps. Env DISLOCATION_BPS, default "15".
func dislocationBps() float64 {
	v := envF("DISLOCATION_BPS", "15")
	if v < 0 {
		return 0
	}
	return v
}

// indexMaxPremiumBps: filter index — tolak beli kalau ask lebih dari sekian
// bps DI ATAS index price (book kemahalan, rawan mean-revert turun lalu jadi
// yatim). Berlaku di semua mode (normal/dip/dislokasi). Env
// INDEX_MAX_PREMIUM_BPS, default "20" bps (P4, 2026-12-05: dulu "10", terlalu
// ketat — ask sering 15-35 bps di atas index saat bounce).
func indexMaxPremiumBps() float64 {
	v := envF("INDEX_MAX_PREMIUM_BPS", "20")
	if v < 0 {
		return 0
	}
	return v
}

// screenResult adalah hasil screening satu pair.
type screenResult struct {
	ok            bool
	isDip         bool
	isDislocation bool
	reason        string
	bid           string
	// dislocationPx: harga beli maker untuk mode dislokasi (index di bawah
	// ambang, dijepit di bawah best ask supaya tetap maker). "" kalau bukan
	// mode dislokasi.
	dislocationPx string
}

// Cache status "pasar lagi jatuh luas" (BTC+ETH sama-sama turun tajam),
// di-refresh paling cepat 60 detik sekali supaya tidak membanjiri API candle.
var (
	dipCacheMu  sync.Mutex
	dipCacheAt  time.Time
	dipCacheVal bool
)

// isMarketDip: true kalau pasar jatuh luas — BTC-USDT turun tajam
// (<= DIP_MARKET_BPS) ATAU rata-rata momentum BTC+ETH <= DIP_MARKET_BPS
// (P1, 2026-12-05: dulu harus BTC DAN ETH sama-sama <= ambang; ETH sering
// stabil saat BTC jatuh dalam, mis. BTC -179 bps sementara ETH cuma -14 bps,
// sehingga dip-buy hampir tidak pernah terpicu di penurunan yang dipimpin
// BTC). Kalau data candle gagal dibaca, kembalikan false (fail-safe: jangan
// dip-buy kalau jatuhnya pasar tidak bisa dikonfirmasi).
func isMarketDip(ctx context.Context, c *polyester.Client) bool {
	dipCacheMu.Lock()
	defer dipCacheMu.Unlock()
	if time.Since(dipCacheAt) < 60*time.Second {
		return dipCacheVal
	}
	btcMom, btcOk := momentum5m(ctx, c, "BTC-USDT")
	ethMom, ethOk := momentum5m(ctx, c, "ETH-USDT")
	val := false
	if btcOk && ethOk {
		val = btcMom <= dipMarketBps() || (btcMom+ethMom)/2 <= dipMarketBps()
		if val {
			log.Printf("dip-buy: pasar jatuh luas (BTC %+.2f bps, ETH %+.2f bps, rata-rata %+.2f bps)", btcMom, ethMom, (btcMom+ethMom)/2)
		}
	}
	dipCacheAt = time.Now()
	dipCacheVal = val
	return val
}

func screenTopLevels() int {
	n := int(envF("SCREEN_TOP_LEVELS", "10"))
	if n < 1 {
		return 1
	}
	if n > 50 {
		return 50
	}
	return n
}

// bookSnapshot mengambil order book sekali dan mengembalikan bid/ask terbaik,
// total qty di N level teratas tiap sisi (untuk imbalance), plus notional
// top-3 ask (qty x price tiga level ask terbaik, untuk gate depth 2026-12-10).
// Tanpa API call tambahan — semua dari satu snapshot yang sama.
func bookSnapshot(ctx context.Context, c *polyester.Client, symbol string) (bid, ask string, bidQty, askQty, top3AskNotional float64, err error) {
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	book, err := c.Orderbook.Get(kctx, symbol, 0)
	if err != nil {
		return "", "", 0, 0, 0, err
	}
	if !book.Available {
		return "", "", 0, 0, 0, fmt.Errorf("orderbook %s belum tersedia", symbol)
	}
	if len(book.Bids) == 0 || len(book.Asks) == 0 {
		return "", "", 0, 0, 0, fmt.Errorf("orderbook %s kosong di salah satu sisi", symbol)
	}

	n := screenTopLevels()

	bids := append([]models.OrderbookLevel(nil), book.Bids...)
	sort.Slice(bids, func(i, j int) bool { return bids[i].Price.Ticks() > bids[j].Price.Ticks() })
	asks := append([]models.OrderbookLevel(nil), book.Asks...)
	sort.Slice(asks, func(i, j int) bool { return asks[i].Price.Ticks() < asks[j].Price.Ticks() })

	bid = bids[0].Price.Format()
	ask = asks[0].Price.Format()

	sumQty := func(levels []models.OrderbookLevel) float64 {
		total := 0.0
		for i := 0; i < n && i < len(levels); i++ {
			s, ferr := levels[i].Qty.Format()
			if ferr != nil {
				continue
			}
			q, perr := strconv.ParseFloat(s, 64)
			if perr == nil && q > 0 {
				total += q
			}
		}
		return total
	}
	bidQty = sumQty(bids)
	askQty = sumQty(asks)
	top3AskNotional = topNotional(asks, 3)
	return bid, ask, bidQty, askQty, top3AskNotional, nil
}

// momentumTF mengembalikan perubahan harga dalam bps pada timeframe tertentu
// (close candle terakhir vs close candle sebelumnya). ok=false kalau data
// tidak cukup untuk menilai. Candle API Polyester sering gagal sesaat
// (deadline_exceeded / temporarily unavailable) — coba ulang sampai 3x
// supaya kandidat bagus tidak ditolak hanya karena data sesaat tidak
// terbaca (perbaikan 2026-12-09: screening menolak 59x dalam 30 menit,
// sebagian besar karena candle gagal, slot jadi kosong dan USDT menganggur).
// Gerbang screening tetap FAIL-CLOSED: kalau setelah 3x masih gagal,
// kembalikan ok=false dan kandidat ditolak.
func momentumTF(ctx context.Context, c *polyester.Client, symbol, tf string) (bps float64, ok bool) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return 0, false
			case <-time.After(500 * time.Millisecond):
			}
		}
		kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := c.MarketData.GetCandles(kctx, &symbol, nil, tf, 3, nil, nil, true)
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		candles := res.Candles
		if len(candles) < 2 {
			return 0, false
		}
		prev, err1 := strconv.ParseFloat(candles[len(candles)-2].Close, 64)
		last, err2 := strconv.ParseFloat(candles[len(candles)-1].Close, 64)
		if err1 != nil || err2 != nil || prev <= 0 || last <= 0 {
			return 0, false
		}
		return (last - prev) / prev * 10000.0, true
	}
	log.Printf("[%s] screening: baca candle %s gagal 3x: %v (momentum dilewati)", symbol, tf, lastErr)
	return 0, false
}

// momentum5m mengembalikan perubahan harga 5 menit terakhir dalam bps
// (close candle 5m terakhir vs close candle sebelumnya). ok=false kalau data
// tidak cukup untuk menilai.
func momentum5m(ctx context.Context, c *polyester.Client, symbol string) (bps float64, ok bool) {
	return momentumTF(ctx, c, symbol, "5m")
}

// momentum1m mengembalikan perubahan harga 1 menit terakhir dalam bps.
// Dipakai untuk konfirmasi pantulan saat dip-buy.
func momentum1m(ctx context.Context, c *polyester.Client, symbol string) (bps float64, ok bool) {
	return momentumTF(ctx, c, symbol, "1m")
}

// momentum1h mengembalikan perubahan harga 1 jam terakhir dalam bps.
// Dipakai untuk deteksi rezim downtrend (P5: floor jual adaptif).
func momentum1h(ctx context.Context, c *polyester.Client, symbol string) (bps float64, ok bool) {
	return momentumTF(ctx, c, symbol, "1h")
}

// downtrendBtc1hBps: ambang momentum BTC 1 jam untuk dianggap downtrend kuat.
// Env SELL_DOWNTREND_BTC_1H_BPS, default "-100" bps (turun 1% dalam 1 jam).
func downtrendBtc1hBps() float64 {
	return envF("SELL_DOWNTREND_BTC_1H_BPS", "-100")
}

// downtrendFloorBps: floor jual tahap 1 saat downtrend kuat.
// Env SELL_DOWNTREND_FLOOR_BPS, default "20" bps (break-even fee VIP 0:
// maker 10 + maker 10; dulu 8 bps era fee lama, di bawah fee sekarang
// sehingga posisi baru saat downtrend pasti rugi fee — 2026-12-21).
func downtrendFloorBps() float64 {
	v := envF("SELL_DOWNTREND_FLOOR_BPS", "20")
	if v < 0 {
		return 0
	}
	return v
}

// Cache status "BTC sedang downtrend kuat (1 jam)", di-refresh paling cepat
// 60 detik sekali supaya tidak membanjiri API candle.
var (
	trendCacheMu  sync.Mutex
	trendCacheAt  time.Time
	trendCacheVal bool
)

// downtrendBtc5mBps: ambang momentum BTC 5 menit untuk FALLBACK saat candle
// 1 jam gagal dibaca (P5 tahan feed mati, 2026-12-05, DWI: "Fallback 5 menit
// (simpel)"). Env SELL_DOWNTREND_BTC_5M_BPS, default "-50" bps (turun 0,5%
// dalam 5 menit = jatuh tajam; momentum 5 menit dibaca dari stream/API yang
// sama dengan dip-buy, jadi tetap jalan saat candle 1 jam mati).
func downtrendBtc5mBps() float64 {
	return envF("SELL_DOWNTREND_BTC_5M_BPS", "-50")
}

// btcDowntrend1h: true kalau momentum BTC 1 jam <= ambang downtrend
// (default -100 bps). Kalau candle 1 jam gagal dibaca, FALLBACK ke momentum
// BTC 5 menit (default <= -50 bps) — P5 tetap aktif saat feed 1 jam mati.
// Kalau keduanya gagal dibaca, false (fail-safe: floor normal 12 bps).
func btcDowntrend1h(ctx context.Context, c *polyester.Client) bool {
	trendCacheMu.Lock()
	defer trendCacheMu.Unlock()
	if time.Since(trendCacheAt) < 60*time.Second {
		return trendCacheVal
	}
	btc1h, ok := momentum1h(ctx, c, "BTC-USDT")
	val := false
	if ok {
		val = btc1h <= downtrendBtc1hBps()
		if val {
			log.Printf("rezim downtrend: momentum BTC 1 jam %+.2f bps <= %+.2f bps, floor jual posisi baru %.2f bps", btc1h, downtrendBtc1hBps(), downtrendFloorBps())
		}
	} else if btc5m, ok5 := momentum5m(ctx, c, "BTC-USDT"); ok5 {
		// Fallback 5 menit: candle 1 jam mati, pakai momentum 5 menit.
		val = btc5m <= downtrendBtc5mBps()
		if val {
			log.Printf("rezim downtrend (fallback 5m): candle 1 jam gagal, momentum BTC 5 menit %+.2f bps <= %+.2f bps, floor jual posisi baru %.2f bps", btc5m, downtrendBtc5mBps(), downtrendFloorBps())
		}
	}
	trendCacheAt = time.Now()
	trendCacheVal = val
	return val
}

// adaptiveProfitFloorBps: floor jual tahap 1 untuk posisi BARU — 8 bps saat
// BTC downtrend kuat (1 jam), MIN_PROFIT_BPS (12 bps) saat netral/naik.
// Dibaca SEKALI saat posisi dibuat (runSlot) lalu diteruskan ke
// sellWithRetry, jadi posisi yang sudah ada tidak berubah floor-nya di
// tengah jalan kalau rezim berbalik.
func adaptiveProfitFloorBps(ctx context.Context, c *polyester.Client) float64 {
	if btcDowntrend1h(ctx, c) {
		return downtrendFloorBps()
	}
	return minProfitBps()
}

// checkDirection menjalankan gerbang screening. ok=true berarti boleh beli.
// Mode normal: momentum naik + imbalance cukup.
// Mode dip-buy: pair jatuh tajam + pasar luas jatuh -> boleh beli (oversold,
// cari pantulan), TAPI hanya kalau momentum 1 menit sudah datar/naik.
// Mode dislokasi: ask >= ambang di bawah index price resmi MM -> boleh beli
// sebagai MAKER di bawah index (mean-reversion ke index), momentum dilewati.
// Imbalance dilonggarkan saat dip-buy / dislokasi.
// Turun pelan (bukan naik, bukan dip tajam, bukan dislokasi) -> tolak.
//
// FILTER INDEX (semua mode): tolak kalau ask lebih dari INDEX_MAX_PREMIUM_BPS
// di atas index — book kemahalan, rawan mean-revert turun lalu jadi yatim.
// Kalau index tidak tersedia di cache, filter dilewati (bukan gerbang safety).
//
// FAIL-CLOSED: kalau data candle (momentum 5m / pantulan 1m) tidak bisa dibaca,
// pair DITOLAK, jangan beli tanpa konfirmasi arah.
// Setelah mode ditentukan, dua gate Hummingbot (2026-12-10) ikut jalan:
// gate A net-edge (floor - fee maker x2 >= MIN_NET_EDGE_BPS) dan gate B
// depth check (notional top-3 ask >= perSlot x MIN_TOP_DEPTH_FACTOR).
// perSlot adalah modal per slot dari main.go; kalau <= 0, gate B fail-open.
// Mengembalikan juga harga bid terbaik supaya pemanggil tidak perlu membaca
// orderbook dua kali (sizeFor memakai bid ini), plus harga beli maker untuk
// mode dislokasi.
func checkDirection(ctx context.Context, c *polyester.Client, symbol string, perSlot float64) screenResult {
	bid, ask, bidQty, askQty, top3AskNotional, err := bookSnapshot(ctx, c, symbol)
	if err != nil {
		return screenResult{reason: fmt.Sprintf("baca orderbook gagal: %v", err)}
	}
	bidF, err1 := strconv.ParseFloat(bid, 64)
	askF, err2 := strconv.ParseFloat(ask, 64)
	if err1 != nil || err2 != nil || bidF <= 0 || askF <= 0 {
		return screenResult{reason: "harga bid/ask tidak valid"}
	}

	// Gerbang 1: spread (berlaku di semua mode).
	mid := (bidF + askF) / 2
	spreadBps := (askF - bidF) / mid * 10000.0
	if spreadBps < minSpreadBps() {
		return screenResult{reason: fmt.Sprintf("spread tipis %.2f bps < %.2f bps", spreadBps, minSpreadBps())}
	}

	// Filter index (semua mode): jangan beli kalau ask kemahalan vs index.
	idx, idxOk := indexPriceFor(symbol)
	if idxOk && idx > 0 {
		premiumBps := (askF - idx) / idx * 10000.0
		if premiumBps > indexMaxPremiumBps() {
			return screenResult{reason: fmt.Sprintf("ask di atas index %+.2f bps > %+.2f bps (kemahalan)", premiumBps, indexMaxPremiumBps())}
		}
	}

	// Gerbang 3 (didahulukan): momentum 5 menit menentukan mode.
	// FAIL-CLOSED: kalau momentum tidak bisa dibaca, tolak, jangan beli buta.
	dipBuy := false
	dislocation := false
	dislocationPx := ""
	mom, momOk := momentum5m(ctx, c, symbol)
	if !momOk {
		return screenResult{reason: "momentum 5m tidak bisa dibaca (candle gagal), ditolak demi keamanan"}
	}
	if mom >= momentumMinBps() {
		// Mode normal: pair naik.
	} else if idxOk && idx > 0 && askF <= idx*(1.0-dislocationBps()/10000.0) {
		// Mode dislokasi: ask sudah >= ambang di bawah index. Beli sebagai
		// MAKER di level diskon (index - ambang), dijepit di bawah best ask
		// supaya tetap maker (kalau dislokasi lebih dalam dari ambang, bid
		// di level diskon akan menembus ask). Momentum dilewati: dislokasi
		// vs index adalah sinyalnya, bukan momentum.
		target := idx * (1.0 - dislocationBps()/10000.0)
		dec := priceDecimals(ask)
		tick := math.Pow(10, -float64(dec))
		if target >= askF {
			target = askF - tick
		}
		if target <= 0 {
			return screenResult{reason: "harga dislokasi tidak valid"}
		}
		dislocationPx = strconv.FormatFloat(target, 'f', dec, 64)
		dislocation = true
		log.Printf("[%s] dislokasi: ask %.2f bps di bawah index %.6f, bid maker @%s", symbol, (askF-idx)/idx*10000.0, idx, dislocationPx)
	} else if mom <= dipMomentumBps() && isMarketDip(ctx, c) {
		// Mode dip-buy: pair jatuh tajam + pasar luas jatuh.
		// Konfirmasi pantulan: momentum 1 menit harus sudah datar/naik,
		// tanda jatuhnya mulai berhenti. Kalau 1 menit masih terjun, tolak.
		// FAIL-CLOSED: kalau pantulan 1m tidak bisa dibaca, tolak dip-buy.
		m1, ok1 := momentum1m(ctx, c, symbol)
		if !ok1 {
			return screenResult{reason: "konfirmasi pantulan 1m tidak bisa dibaca (candle gagal), dip-buy ditolak"}
		}
		if m1 < dipBounceMinBps() {
			return screenResult{reason: fmt.Sprintf("dip belum memantul: momentum 1m %+.2f bps < %+.2f bps", m1, dipBounceMinBps())}
		}
		log.Printf("[%s] dip-buy konfirmasi pantulan: momentum 1m %+.2f bps", symbol, m1)
		dipBuy = true
	} else {
		return screenResult{reason: fmt.Sprintf("momentum turun %+.2f bps < %+.2f bps", mom, momentumMinBps())}
	}

	// Gate A — net edge (Hummingbot, 2026-12-10): edge bersih = floor jual
	// posisi baru ini - fee maker beli - fee maker jual TP harus >=
	// MIN_NET_EDGE_BPS. Floor yang dipakai adalah floor adaptif yang sama
	// dengan yang akan dipakai jual (12 bps normal, 8 bps saat downtrend).
	// Pagar pengaman: kalau fee maker naik, trade yang tipis ditolak
	// supaya siklus tidak rugi bersih kena fee.
	floorBps := adaptiveProfitFloorBps(ctx, c)
	if edge := netEdgeBps(floorBps, makerFeeBps()); edge < minNetEdgeBps() {
		return screenResult{reason: fmt.Sprintf("net edge %.2f bps < %.2f bps (floor %.2f bps, fee maker %.2f bps)", edge, minNetEdgeBps(), floorBps, makerFeeBps())}
	}

	// Gate B — depth check (Hummingbot, 2026-12-10): notional top-3 ask
	// harus >= perSlot x MIN_TOP_DEPTH_FACTOR. Pair yang book-nya terlalu
	// tipis ditolak: sinyal dari book tipis tidak bisa dipercaya (harga
	// bisa bergerak jauh hanya karena order kita sendiri). Fail-open kalau
	// perSlot tidak bisa dihitung — jangan sampai slot kelaparan karena
	// angka modal tidak terbaca.
	if perSlot > 0 {
		if need := perSlot * minTopDepthFactor(); top3AskNotional < need {
			return screenResult{reason: fmt.Sprintf("depth tipis: notional top-3 ask $%.2f < $%.2f (perSlot $%.2f x %.2f)", top3AskNotional, need, perSlot, minTopDepthFactor())}
		}
	} else {
		log.Printf("[%s] depth check dilewati (perSlot tidak valid: %.4f)", symbol, perSlot)
	}

	// Gerbang 2: imbalance bid/ask (ambang dilonggarkan saat dip-buy / dislokasi).
	if askQty <= 0 {
		return screenResult{reason: "qty ask 0"}
	}
	imb := bidQty / askQty
	minImb := minImbalance()
	if dipBuy || dislocation {
		minImb = dipMinImbalance()
	}
	if imb < minImb {
		return screenResult{reason: fmt.Sprintf("bid lemah: imbalance %.2f < %.2f (bid %.4f / ask %.4f)", imb, minImb, bidQty, askQty)}
	}

	if dislocation {
		log.Printf("[%s] screening lolos (DISLOKASI): spread %.2f bps, imbalance %.2f, momentum %+.2f bps, bid maker @%s", symbol, spreadBps, imb, mom, dislocationPx)
	} else if dipBuy {
		log.Printf("[%s] screening lolos (DIP-BUY): spread %.2f bps, imbalance %.2f, momentum %+.2f bps", symbol, spreadBps, imb, mom)
	} else {
		log.Printf("[%s] screening lolos: spread %.2f bps, imbalance %.2f, momentum %+.2f bps", symbol, spreadBps, imb, mom)
	}
	return screenResult{ok: true, isDip: dipBuy, isDislocation: dislocation, bid: bid, dislocationPx: dislocationPx}
}
