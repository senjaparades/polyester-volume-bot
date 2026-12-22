package main

// orphans.go: jual ulang posisi yatim otomatis.
//
// Masalah yang diperbaiki: posisi yang gagal dijual dicatat yatim, lalu pair-nya
// di-blacklist (nextFree melewatinya) dan tidak ada yang menjualnya lagi —
// modal diam. Itu yang menumpuk jadi ~$2.127 pada 2026-12-03.
// relistOrphans memindai SEMUA saldo kripto tiap 60 detik dan menjual ulang
// yang tidak punya order jual terbuka dan tidak dipegang slot:
//   - saldo dari map yatim (gagal jual di siklus)
//   - saldo dari instance mati / sebelum bot jalan (tidak ada di map yatim)
//   - saldo diam lainnya yang nilainya >= MIN_ORDER
//
// Harga jual: tanpa floor (harga beli tidak diketahui) — post-only di ask +
// offset (floorPx=""), timeout 30 menit lalu lepas di pasar via sellWithRetry.
// Setelah terjual habis: hapus dari map yatim + hapus cooldown supaya pair
// bisa dibeli lagi. Debu di bawah MIN_ORDER dilewati (tidak bisa dijual,
// bursa menolak di bawah minimum notional).

import (
	"context"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

// knownAssetIDs memetakan asset_id -> symbol pair "-USDT" untuk aset yang dikenal.
// Aset tak dikenal (mis. id=42) dilewati — tidak bisa dijual karena pair-nya
// tidak diketahui.
var knownAssets = []string{
	"BTC", "ETH", "LTC", "SOL", "BONK", "POL", "DOGE", "XRP", "HYPE", "TRX",
	"XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH", "WLD", "SHIB",
}

func knownAssetIDs(c *polyester.Client) map[uint32]string {
	out := map[uint32]string{}
	for _, name := range knownAssets {
		if id := c.Catalogs.LedgerIDForAsset(name); id != nil {
			out[*id] = name + "-USDT"
		}
	}
	return out
}

var (
	relistingMu sync.Mutex
	relisting   = map[string]bool{}
)

// sellableBalance mengembalikan saldo yang BENAR-BENAR bisa dijual:
// field Available, bukan Trading total. Trading mencakup dana yang
// terkunci (Reserved) — mis. reward klaim harian USDC 100 pada
// 2026-12-14: trading=100, reserved=100, available=0, tanpa order/
// trigger terbuka. Memakai Trading membuat relist mencoba menjualnya
// tiap 60 detik dan selalu gagal "Insufficient funds" (152x dalam
// 15 menit, termasuk 5x shrink buta tiap percobaan). Saldo terkunci
// dilewati; begitu kuncinya lepas (available > 0), relist menjualnya
// di siklus berikutnya. Available kosong (respons lama tanpa field
// itu) -> fallback ke Trading seperti perilaku semula.
func sellableBalance(b models.AssetBalance) (float64, error) {
	raw := b.Available
	if strings.TrimSpace(raw) == "" {
		raw = b.Trading
	}
	s, err := codecs.FormatLedgerU128(raw, codecs.LedgerScale)
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(strings.TrimSpace(s), 64)
}

// relistVerdict: keputusan verifikasi ulang sebelum relist menjual.
//   - relistProceed: tidak dipegang slot, tidak ada order jual -> jual.
//   - relistAbortManaged: sudah ada order jual -> posisi terurus, hapus
//     catatan yatim.
//   - relistAbortHeld: dipegang slot tapi TIDAK ada order jual -> batal
//     siklus ini, tapi CATAT yatim (bukan hapus) supaya nextFree berhenti
//     mengklaim pair ini untuk screening/buy baru dan relist berikutnya
//     bisa menjual. Menghapus catatan di sini membuat relist batal
//     berulang selamanya bila klaim slot hanya screening sesaat yang
//     kebetulan selalu menimpa cek ulang (BNB 2026-12-19).
type relistVerdict int

const (
	relistProceed relistVerdict = iota
	relistAbortManaged
	relistAbortHeld
)

func relistVerdictFor(held, openSell bool) relistVerdict {
	if openSell {
		return relistAbortManaged
	}
	if held {
		return relistAbortHeld
	}
	return relistProceed
}

// relistOrphans memindai saldo dan menjual ulang posisi yatim. Dipanggil
// berkala dari loop utama (tiap 60 detik). Setiap posisi dijual di goroutine
// sendiri supaya loop utama tidak tertahan sampai timeout 30 menit.
// dry=true: hanya mencatat rencana, tidak memasang order.
func relistOrphans(ctx context.Context, client *polyester.Client, minNotional float64, dry bool) {
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := client.Balances.List(kctx, "main", nil)
	if err != nil {
		log.Printf("relist yatim: baca saldo gagal: %v", err)
		return
	}
	octx, cancel2 := context.WithTimeout(ctx, 10*time.Second)
	defer cancel2()
	orders, err := client.Orders.ListOpen(octx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Printf("relist yatim: baca open order gagal: %v", err)
		return
	}
	sellSet := map[string]bool{}
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sellSet[*s] = true
		}
	}
	// OCO (2026-12-09): order jual OCO TIDAK muncul di ListOpen — kedua
	// leg-nya hidup di Triggers API. Tanpa ini, posisi yang dipegang OCO
	// salah dikira yatim begitu state OCO di memori hilang (restart/VM
	// diganti): relist mencoba jual ulang tiap 60 detik dan selalu gagal
	// "Insufficient funds" karena dananya terkunci di OCO (LTC 12,86,
	// ~$457, list 2FabaHqU8, 133x dalam 15 menit), plus pair-nya
	// ter-blacklist sebagai yatim. Baca trigger sell yang masih hidup
	// (created/armed/running/paused) dan anggap simbolnya sudah punya
	// order jual. Kalau baca trigger gagal, batalkan siklus ini seperti
	// halnya ListOpen gagal — jangan sampai salah kira yatim.
	// ocoList/ocoCreated melacak OCO jual tertua per simbol untuk
	// menegakkan deadline OCO yatim (lihat bawah).
	ocoList := map[string]string{}
	ocoCreated := map[string]time.Time{}
	{
		tctx, tcancel := context.WithTimeout(ctx, 10*time.Second)
		defer tcancel()
		var pageToken *string
		for {
			trigs, terr := client.Triggers.List(tctx, nil, nil, nil, []string{"created", "armed", "running", "paused"}, 100, pageToken)
			if terr != nil {
				log.Printf("relist yatim: baca trigger gagal: %v", terr)
				return
			}
			for _, t := range trigs.Triggers {
				if !strings.EqualFold(t.Side, "sell") {
					continue
				}
				var sym string
				if s := strings.TrimSpace(t.Symbol); s != "" {
					sym = s
				} else if s := client.Catalogs.SymbolForSymbolID(t.SymbolID); s != nil {
					sym = *s
				}
				if sym == "" {
					continue
				}
				sellSet[sym] = true
				// Catat OCO tertua per simbol (CreatedAt bisa nil).
				if t.CreatedAt != nil {
					if prev, ok := ocoCreated[sym]; !ok || t.CreatedAt.Before(prev) {
						ocoCreated[sym] = *t.CreatedAt
						ocoList[sym] = t.OrderListID
					}
				}
			}
			if trigs.NextPageToken == "" {
				break
			}
			pageToken = &trigs.NextPageToken
		}
	}
	held := heldSymbols()
	quote := quoteAsset()
	idToSym := knownAssetIDs(client)

	// Tegakkan deadline OCO yatim (perbaikan 2026-12-09): OCO yang dibuat
	// sebelum restart tidak punya pemilik di memori, jadi tidak ada yang
	// membatalkan saat deadline 20 menit lewat — OCO bisa hidup selamanya
	// (LTC 2FabaHqU8 lewat deadline 01:35 WIB tanpa dibatalkan; untungnya
	// SL 35,41 melindungi downside). Kalau OCO yatim sudah lebih tua dari
	// SELL_TIMEOUT_MIN, batalkan dan hapus dari sellSet supaya loop relist
	// di bawah menjual ulang lewat jalur normal (OCO baru atau jual limit).
	// Hanya untuk simbol yang TIDAK dipegang slot aktif — slot mengelola
	// OCO-nya sendiri dan menegakkan deadline-nya sendiri (sellOCO).
	if sellTimeoutMin() > 0 {
		for sym, listID := range ocoList {
			if held[sym] {
				continue
			}
			created, ok := ocoCreated[sym]
			if !ok || listID == "" {
				continue
			}
			age := time.Since(created)
			if age <= time.Duration(sellTimeoutMin())*time.Minute {
				continue
			}
			kctx, kcancel := context.WithTimeout(ctx, 10*time.Second)
			_, kerr := client.Triggers.CancelOco(kctx, nil, listID, nil)
			kcancel()
			if kerr != nil {
				log.Printf("relist yatim: [%s] batal OCO yatim %s gagal: %v", sym, listID, kerr)
				continue
			}
			log.Printf("relist yatim: [%s] OCO yatim %s dibatalkan (umur %.0f menit > %.0f menit), jual ulang lewat jalur normal", sym, listID, age.Minutes(), sellTimeoutMin())
			delete(sellSet, sym)
		}
	}

	// Saldo per simbol (untuk pembersihan yatim hantu di bawah).
	// Pakai saldo yang bisa dijual (Available), bukan Trading total:
	// saldo terkunci penuh terbaca 0 di sini sehingga entri yatimnya
	// dibersihkan sebagai hantu dan pair tidak ter-blacklist.
	balBySym := map[string]float64{}
	for _, b := range res.Balances {
		sym, ok := idToSym[b.AssetID]
		if !ok {
			continue
		}
		base := strings.TrimSuffix(sym, "-"+quote)
		if base == quote {
			continue
		}
		if bal, perr := sellableBalance(b); perr == nil {
			balBySym[sym] = bal
		}
	}

	for _, b := range res.Balances {
		sym, ok := idToSym[b.AssetID]
		if !ok {
			continue
		}
		base := strings.TrimSuffix(sym, "-"+quote)
		if base == quote {
			continue
		}
		// Hanya saldo Available yang bisa dijual; saldo Trading yang
		// terkunci (Reserved) selalu ditolak "Insufficient funds".
		bal, perr := sellableBalance(b)
		if perr != nil || bal <= 0 {
			continue
		}
		if sellSet[sym] {
			continue
		}
		relistingMu.Lock()
		if relisting[sym] {
			relistingMu.Unlock()
			continue
		}
		relistingMu.Unlock()

		// Nilai posisi: saldo x best bid. Di bawah minimum -> debu, lewati.
		bid, _, berr := bestBidAsk(ctx, client, sym)
		if berr != nil {
			log.Printf("relist yatim: [%s] baca harga gagal: %v", sym, berr)
			continue
		}
		bidF, perr := strconv.ParseFloat(bid, 64)
		if perr != nil || bidF <= 0 || bal*bidF < minNotional {
			continue
		}
		if held[sym] {
			// Pair sedang dipegang slot tapi saldo bebas >= minimum
			// tanpa order jual. Bisa posisi slot yang sell-nya belum
			// terpasang, bisa juga klaim sesaat slot yang baru
			// screening pair ini (slots[i] diisi sebelum screening).
			// Catat yatim supaya nextFree berhenti mengklaim pair ini
			// untuk screening/buy baru; relist berikutnya menjualnya
			// begitu slot lepas dan tetap tidak ada order jual.
			// Tanpa catatan ini relist batal berulang selamanya:
			// BNB 2,434937 (~$1.109) pada 2026-12-19 09:57-10:02 UTC,
			// buy terisi saat VM diganti, lalu tiap relist batal
			// karena slot screening mengklaim BNB tepat pada cek
			// ulang 3 detik, posisi tanpa sell/stop-loss.
			recordOrphan(sym, bal)
			continue
		}

		relistingMu.Lock()
		relisting[sym] = true
		relistingMu.Unlock()
		log.Printf("relist yatim: [%s] saldo %.6f (~$%.2f) tanpa order jual, jual ulang", sym, bal, bal*bidF)
		go func(symbol string, qty float64) {
			defer func() {
				relistingMu.Lock()
				delete(relisting, symbol)
				relistingMu.Unlock()
			}()
			// Verifikasi ulang sebelum menjual (perbaikan 2026-12-12):
			// snapshot saldo/order di atas bisa basi tepat setelah sell
			// pasar terisi — saldo terbaca masih posisi lama padahal
			// sudah terjual, slot sudah bebas, dan tidak ada order jual
			// terbuka, jadi posisi hantu dikira yatim (SOL 15,625112
			// ~$905 pada 15:29 UTC, 1 detik setelah sell pasar terisi).
			// Goroutine ini lalu balapan dengan siklus baru pair yang
			// sama: saldo hasil buy baru terbaca sebagai "saldo cukup"
			// dan percobaan jualnya berulang kali gagal Insufficient
			// funds karena dana terkunci sell siklus baru (14x dalam
			// 15 menit); kalau sell siklus baru belum terpasang, posisi
			// baru malah bisa terjual tanpa floor. Tunggu sebentar lalu
			// cek ulang: pair dipegang slot / sudah ada order jual
			// terbuka / saldo segar jauh di bawah qty snapshot -> batal,
			// ini bukan yatim asli.
			sleepCtx(ctx, 3*time.Second)
			if ctx.Err() != nil {
				return
			}
			if verdict := relistVerdictFor(heldSymbols()[symbol], hasOpenSell(ctx, client, symbol)); verdict != relistProceed {
				if verdict == relistAbortHeld {
					// Dipegang slot (mungkin cuma klaim screening
					// sesaat) tapi tidak ada order jual: catat
					// yatim, jangan hapus, supaya nextFree
					// berhenti mengklaim pair ini dan relist
					// berikutnya benar-benar menjual (BNB
					// 2026-12-19, lihat catatan di pemindaian).
					recordOrphan(symbol, qty)
					log.Printf("relist yatim: [%s] batal jual ulang, pair dipegang slot tanpa order jual, dicatat yatim supaya screening berhenti mengklaim", symbol)
				} else {
					deleteOrphan(symbol)
					log.Printf("relist yatim: [%s] batal jual ulang, sudah ada order jual (balapan siklus baru)", symbol)
				}
				return
			}
			if fresh, ferr := baseBalanceStable(ctx, client, symbol, qty); ferr == nil {
				if fresh < qty*0.5 {
					deleteOrphan(symbol)
					log.Printf("relist yatim: [%s] batal jual ulang, saldo segar %.6f jauh di bawah snapshot %.6f (bacaan basi, posisi sudah terjual)", symbol, fresh, qty)
					return
				}
				if fresh < qty {
					qty = fresh
				}
			}
			if verdict := relistVerdictFor(heldSymbols()[symbol], hasOpenSell(ctx, client, symbol)); verdict != relistProceed {
				if verdict == relistAbortHeld {
					recordOrphan(symbol, qty)
					log.Printf("relist yatim: [%s] batal jual ulang, pair dipegang slot tanpa order jual, dicatat yatim supaya screening berhenti mengklaim", symbol)
				} else {
					deleteOrphan(symbol)
					log.Printf("relist yatim: [%s] batal jual ulang, sudah ada order jual (balapan siklus baru)", symbol)
				}
				return
			}
			var deadline time.Time
			if sellTimeoutMin() > 0 {
				deadline = time.Now().Add(time.Duration(sellTimeoutMin()) * time.Minute)
			}
			remaining, rerr := sellWithRetry(ctx, client, symbol, qty, dry, "", deadline, minProfitBps())
			if rerr != nil {
				recordOrphan(symbol, remaining)
				log.Printf("relist yatim: [%s] jual ulang gagal, sisa %.6f tetap yatim: %v", symbol, remaining, rerr)
				return
			}
			deleteOrphan(symbol)
			clearCooldown(symbol)
			log.Printf("relist yatim: [%s] terjual habis, pair bisa dibeli lagi", symbol)
		}(sym, bal)
	}

	// Bersihkan yatim hantu: entri yatim yang posisinya sudah tidak ada
	// (saldo nol/debu dan tidak ada order jual terbuka). Ini terjadi kalau
	// slot menyerah menunggu status order (baca order timeout/putus) lalu
	// gagal memasang ulang sell karena dananya terkunci di order jual asli
	// — order asli itu kemudian terisi sendiri, tapi entri yatimnya tertinggal
	// dan nextFree terus melewati pair itu sampai bot di-restart.
	// Yatim dengan order jual masih terbuka TIDAK dibersihkan: posisinya
	// memang masih dipegang, dan akan dibersihkan otomatis begitu sell-nya
	// terisi (saldo jadi nol) atau dibatalkan sweep.
	for _, sym := range orphanSymbols() {
		if sellSet[sym] || held[sym] {
			continue
		}
		bal := balBySym[sym]
		if bal > 0 {
			bid, _, berr := bestBidAsk(ctx, client, sym)
			if berr != nil {
				continue
			}
			bidF, perr := strconv.ParseFloat(bid, 64)
			if perr != nil || bidF <= 0 || bal*bidF >= minNotional {
				continue // yatim asli (saldo cukup), biarkan loop utama menanganinya
			}
		}
		deleteOrphan(sym)
		clearCooldown(sym)
		log.Printf("relist yatim: [%s] yatim hantu dibersihkan (saldo %.6f, tanpa order jual)", sym, bal)
	}
}

// hasOpenSell membaca ulang order terbuka dan melaporkan apakah simbol
// sudah punya order jual. Dipakai verifikasi ulang relist yatim sebelum
// menjual (lihat relistOrphans). Gagal baca -> true (anggap sudah ada):
// lebih aman melewatkan satu siklus relist (60 detik lagi dicoba lagi)
// daripada menjual posisi yang sebenarnya sudah dipegang order lain.
func hasOpenSell(ctx context.Context, client *polyester.Client, symbol string) bool {
	octx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	orders, err := client.Orders.ListOpen(octx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Printf("relist yatim: [%s] verifikasi order jual gagal, batal demi aman: %v", symbol, err)
		return true
	}
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil && *s == symbol {
			return true
		}
	}
	return false
}

// orphanCount mengembalikan jumlah pair yatim saat ini (untuk log/monitor).
func orphanCount() int {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	return len(orphans)
}

// orphanSymbols mengembalikan daftar pair yang tercatat yatim saat ini.
func orphanSymbols() []string {
	slotsMu.Lock()
	defer slotsMu.Unlock()
	out := make([]string, 0, len(orphans))
	for s := range orphans {
		out = append(out, s)
	}
	return out
}


// placementTimeOrphan membaca waktu pasang order dari ClientOrderID
// slot-sell-<unixnano>-<seq> (sama seperti cleansells) ATAU
// slm-<unixnano> (jual pasar stop-loss/timeout/sweep, orders.go).
// Dulu hanya format slot-sell yang dipahami (butuh >=3 bagian), sehingga
// sell pasar stop-loss yang nyangkut TIDAK PERNAH disapu sweep: relist
// melewatinya karena masih ada order jual terbuka, dan sweep melewatinya
// karena umurnya tidak bisa dibaca — sell basi menggantung selamanya di
// atas harga pasar yang jatuh (mis. XRP 381,27 @0,7435 sejak 22:48 UTC
// saat harga sudah ~0,72). Perbaikan: kenali juga format slm-.
func placementTimeOrphan(cid string) (time.Time, bool) {
	parts := strings.Split(cid, "-")
	if len(parts) < 2 {
		return time.Time{}, false
	}
	nsStr := parts[len(parts)-2]
	if len(parts) == 2 {
		// slm-<unixnano>: unixnano adalah bagian terakhir.
		nsStr = parts[1]
	}
	ns, err := strconv.ParseInt(nsStr, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

// sweepStaleSells menyapu sell yang sudah lebih tua dari SELL_TIMEOUT_MIN.
// Masalah yang diperbaiki: timeout jual 30 menit itu hidup di goroutine
// runSlot instance yang memasang sell. Kalau instance mati (VM diganti),
// timeout-nya ikut mati dan sell nyangkut di floor selamanya — relistOrphans
// tidak menolong karena ia melewati simbol yang sudah punya sell terbuka.
// Sweep ini jalan tiap 60 detik (bersama relistOrphans): batalkan sell yang
// umurnya > ambang, lalu jual pasar sisanya. Dengan begitu instance baru
// otomatis membersihkan sell basi peninggalan instance mati.
// Debu di bawah minNotional TIDAK disapu: jual pasar bursa menolak qty di
// bawah minimum pair, jadi membatalkan sell-nya justru mengubah posisi yang
// masih bisa terjual di floor menjadi yatim tanpa order jual (relist juga
// melewati debu). Sell debu dibiarkan jalan di floor-nya.
func sweepStaleSells(ctx context.Context, client *polyester.Client, minNotional float64, dry bool) {
	timeoutMin := sellTimeoutMin()
	if timeoutMin <= 0 {
		return
	}
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	orders, err := client.Orders.ListOpen(kctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Printf("sweep sell basi: ListOpen gagal: %v", err)
		return
	}
	now := time.Now()
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		symPtr := client.Catalogs.SymbolForSymbolID(o.SymbolID)
		if symPtr == nil {
			continue
		}
		sym := *symPtr
		pt, ok := placementTimeOrphan(o.ClientOrderID)
		if !ok {
			continue
		}
		ageMin := now.Sub(pt).Minutes()
		if ageMin < timeoutMin {
			continue
		}
		qty, _ := o.LeavesQty.Format()
		// Debu: nilai sell di bawah minimum — jangan dibatalkan, biarkan
		// sell floor-nya tetap jalan (jual pasar pasti ditolak bursa).
		if qtyF, qerr := strconv.ParseFloat(strings.TrimSpace(qty), 64); qerr == nil {
			if pxF, perr := strconv.ParseFloat(strings.TrimSpace(o.Price.Format()), 64); perr == nil && qtyF > 0 && pxF > 0 && qtyF*pxF < minNotional {
				log.Printf("[%s] sweep: sell basi umur %.1f mnt tapi nilai ~$%.2f di bawah minimum $%.2f (debu) — biarkan sell floor jalan, tidak dibatalkan", sym, ageMin, qtyF*pxF, minNotional)
				continue
			}
		}
		log.Printf("[%s] sweep: sell basi umur %.1f mnt (>%.0f mnt), batal %s qty=%s @%s -> jual pasar", sym, ageMin, timeoutMin, o.OrderID, qty, o.Price.Format())
		if dry {
			continue
		}
		cctx, ccancel := context.WithTimeout(ctx, 10*time.Second)
		_, cerr := client.Orders.Cancel(cctx, nil, models.OrderKeyByID(o.OrderID), &sym, nil, nil)
		ccancel()
		if cerr != nil {
			log.Printf("[%s] sweep: batal sell basi gagal: %v", sym, cerr)
			continue
		}
		sold, merr := sellMarket(ctx, client, sym, qty, dry)
		if merr != nil {
			log.Printf("[%s] sweep: jual pasar gagal: %v (terjual %s)", sym, merr, sold)
			continue
		}
		log.Printf("[%s] sweep: jual pasar selesai, terjual %s", sym, sold)
	}
}
