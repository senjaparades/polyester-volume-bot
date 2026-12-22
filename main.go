package main

// main.go: entry point, loop penjadwalan slot, dan eksekusi siklus order.
//
// Alur per slot kosong:
//   1. pilih kandidat teratas (PAIRS jika diisi) yang belum dipegang slot lain
//   2. qty beli = modal per slot / best bid, dibulatkan ke 6 desimal
//   3. buyPostOnly (reprice tiap 15 detik), lalu sellPostOnly dengan jumlah yang terisi
//   4. slot kembali kosong; sisa posisi yang gagal dijual dicatat sebagai "yatim"
//      dan pair-nya tidak dibeli lagi sampai dijual manual
//
// Env:
//   BOT_LIVE=1     kirim order sungguhan ke TESTNET
//   MAX_CYCLES     batas jumlah siklus saat live (default 2; 0 = tanpa batas)
//   PAIRS          daftar pair dipisah koma, mis. BTC-USDT,ETH-USDT,SOL-USDT (kosong = semua kandidat)
//   ICEBERG=1      aktifkan native iceberg (DisplayQty) pada tiap order limit post-only
//   OCO=1          jual via OCO (TakeProfit + StopLoss) di bursa
//   POV=1          beli via trigger POV (Percentage of Volume) menggantikan buy post-only;
//                  POV_RATE_BPS (default 1000) dan POV_DURATION_MS (default 300000) mengatur rate/durasi
//   MIX=1          routing campuran: slot normal beli POV, slot dip/dislokasi beli maker
//                  post-only, POV tanpa isi fallback sekali ke maker (lihat mix.go)

import (
	"context"
	"errors"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/publicid"
)

func parseBoolEnv(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

// cleanupOrphanBuysEnabled: default aktif; matikan dengan CLEANUP_ORPHAN_BUYS=0.
func cleanupOrphanBuysEnabled() bool {
	if v := strings.TrimSpace(os.Getenv("CLEANUP_ORPHAN_BUYS")); v != "" {
		return parseBoolEnv("CLEANUP_ORPHAN_BUYS")
	}
	return true
}

// cleanupOrphanBuys membatalkan semua order BUY yang masih terbuka saat startup.
// Order buy yatim (dari instance yang mati) mengunci modal USDT dan bikin
// buy baru gagal "Insufficient funds". Order SELL tidak disentuh karena itu
// untuk posisi yang sudah dimiliki. Gagal baca/batal dicatat, tidak fatal.
func cleanupOrphanBuys(ctx context.Context, client *polyester.Client) {
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	orders, err := client.Orders.ListOpen(kctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Printf("cleanup order buy yatim: baca open order gagal: %v", err)
		return
	}
	n := 0
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "buy") {
			continue
		}
		sym := ""
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sym = *s
		}
		kctx2, cancel2 := context.WithTimeout(ctx, 10*time.Second)
		_, cerr := client.Orders.Cancel(kctx2, nil, models.OrderKeyByID(o.OrderID), &sym, nil, nil)
		cancel2()
		if cerr != nil {
			log.Printf("cleanup order buy yatim: batal %s (%s) gagal: %v", o.OrderID, sym, cerr)
			continue
		}
		n++
		log.Printf("cleanup order buy yatim: batal %s (%s)", o.OrderID, sym)
	}
	if n > 0 {
		log.Printf("cleanup order buy yatim: %d order dibatalkan, modal bebas lagi", n)
	}
}

func main() {
	cfg := loadBotConfig()
	icebergOn := parseBoolEnv("ICEBERG")
	setIcebergEnabled(icebergOn)
	ocoOn := parseBoolEnv("OCO")
	setOCOEnabled(ocoOn)
	povCfg := loadPOVConfig()
	setPOVEnabled(povCfg.Enabled)
	mixOn := loadMixConfig()
	setMixEnabled(mixOn)

	if cfg.Live {
		log.Printf("MODE LIVE (TESTNET): order sungguhan. Batas siklus: %d (0 = tanpa batas)", cfg.MaxCycles)
	} else {
		log.Println("MODE DRY-RUN: tidak ada order yang dikirim")
	}
	if icebergOn {
		log.Println("MODE ICEBERG: AKTIF (DisplayQty otomatis dihitung per order)")
	} else {
		log.Println("MODE ICEBERG: NONAKTIF (order tampil penuh)")
	}
	if ocoOn {
		log.Println("MODE OCO: AKTIF (jual via OCO: TakeProfit + StopLoss otomatis di bursa)")
	} else {
		log.Println("MODE OCO: NONAKTIF (jual limit + stop-loss manual bot)")
	}
	if povCfg.Enabled {
		log.Printf("MODE POV: AKTIF (beli via Percentage of Volume, rate %d bps, durasi %d ms)", povCfg.RateBps, povCfg.DurationMs)
	} else {
		log.Println("MODE POV: NONAKTIF (beli limit post-only)")
	}
	if mixOn {
		log.Println("MODE MIX: AKTIF (normal=POV, dip/dislokasi=maker post-only, POV kosong fallback maker, jual bertahap+stop-loss manual)")
	} else {
		log.Println("MODE MIX: NONAKTIF (satu jalur beli untuk semua slot)")
	}

	// SDK v0.36+: DefaultAccountID harus public ID "acc_..."; ID lama tanpa
	// prefix ditolak (websocket subscribe gagal). Tanpa ID = akun utama.
	accountID := cfg.AccountID
	if n, err := strconv.ParseUint(strings.TrimSpace(accountID), 10, 64); err == nil && n > 0 {
		accountID = publicid.Format(publicid.Account, n)
	} else if accountID != "" && !strings.HasPrefix(accountID, "acc_") {
		// ID lama berupa base58 polos tanpa prefix kind.
		accountID = "acc_" + accountID
	}
	var accountIDPtr *string
	if strings.HasPrefix(accountID, "acc_") {
		accountIDPtr = &accountID
	}
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         os.Getenv("POLYESTER_API_KEY_ID"),
		APIPrivateKey:    auth.NewSecret(os.Getenv("POLYESTER_API_PRIVATE_KEY")),
		DefaultAccountID: accountIDPtr,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()

	ctx := context.Background()
	// Tunggu katalog dengan retry: API testnet kadang sedang restart
	// ("The service is starting...") tepat saat bot start; langsung
	// log.Fatal membuat bot crash-loop padahal API pulih <1 menit lagi.
	// Coba sampai 10 menit sebelum menyerah.
	catalogReady := false
	for attempt := 1; attempt <= 60; attempt++ {
		if err := client.WaitForCatalogs(ctx); err != nil {
			log.Printf("tunggu katalog gagal (percobaan %d/60): %v", attempt, err)
			// 403 = blokir Cloudflare/WAF: retry rapat menjaga blokir
			// tetap hidup (2026-12-20). Backoff bertahap 60-300 detik.
			if isForbiddenErr(err) {
				time.Sleep(catalogForbiddenBackoff(attempt))
			} else {
				time.Sleep(10 * time.Second)
			}
			continue
		}
		catalogReady = true
		break
	}
	if !catalogReady {
		log.Fatal("katalog tidak siap setelah 60 percobaan (10 menit)")
	}

	if err := logBalances(ctx, client); err != nil {
		logErr("*", "saldo awal", err)
	}

	// Bersihkan order BUY yatim dari instance lama (restart / VM diganti):
	// order buy yang tidak dilacak slot mana pun mengunci modal USDT.
	// Order SELL dibiarkan (itu untuk posisi yang sudah dimiliki).
	// Default aktif; matikan dengan CLEANUP_ORPHAN_BUYS=0.
	if cfg.Live && cleanupOrphanBuysEnabled() {
		cleanupOrphanBuys(ctx, client)
	}

	tr := newOrderTracker(func(o models.Order) {
		log.Printf("order selesai (stream): id=%s status=%s", o.OrderID, o.Status)
	})
	// Registry fill via stream untuk waitUntilTerminalOrTimeout (orders.go):
	// order yang terminal menurut stream dipakai sebagai bukti fill saat
	// REST GetOrder timeout terus (perbaikan 2026-12-10).
	streamTracker = tr
	go watchOrders(ctx, client, accountID, tr)

	// Jual ulang posisi yatim tiap 60 detik (hanya saat live): saldo kripto
	// tanpa order jual dan tanpa slot dijual ulang otomatis, supaya modal
	// tidak diam. Lihat orphans.go.
	var lastRelist time.Time

	for {
		if cfg.Live && cfg.MaxCycles > 0 && cyclesStarted.Load() >= cfg.MaxCycles {
			if slotsBusy() == 0 {
				for sym, q := range orphanSnapshot() {
					log.Printf("PERHATIAN: posisi belum terjual %s qty=%s, jual manual", sym, q)
				}
				log.Printf("batas %d siklus tercapai, bot berhenti", cfg.MaxCycles)
				return
			}
			sleepCtx(ctx, loopInterval)
			continue
		}

		cands, err := simpleCandidates(ctx, client, cfg.QuoteAsset, cfg.TopTrend, cfg.TopGain, cfg.TopLose, cfg.MaxPumpBps)
		if err != nil {
			logErr("*", "scanner", err)
			sleepCtx(ctx, loopInterval)
			continue
		}
		if len(cfg.PairFilter) > 0 {
			var f []string
			for _, c := range cands {
				if cfg.PairFilter[c] {
					f = append(f, c)
				}
			}
			cands = f
		}

		// Jual ulang yatim (tiap 60 detik, hanya saat live).
		if cfg.Live && time.Since(lastRelist) >= 60*time.Second {
			lastRelist = time.Now()
			relistOrphans(ctx, client, cfg.MinNotional, false)
			// Sapu sell basi peninggalan instance mati (timeout 30 mnt yang
			// hilang saat VM diganti). Tanpa ini sell nyangkut di floor
			// selamanya karena relist melewati simbol yang sudah punya sell.
			sweepStaleSells(ctx, client, cfg.MinNotional, false)
		}

		bal, err := freeQuoteBalance(ctx, client)
		if err != nil {
			logErr("*", "saldo", err)
			sleepCtx(ctx, loopInterval)
			continue
		}
		perSlot := bal * fundsFactor() / numSlots
		equity := bal
		// Ukuran slot dari TOTAL EQUITY (cash + nilai posisi), bukan cash saja —
		// rumus lama menyisakan ~35% cash menganggur walau 5 slot penuh.
		// Dijepit ke saldo bebas supaya beli tidak melebihi uang yang ada.
		// Dihitung hanya bila ada slot kosong, karena per-slot cuma dipakai saat beli.
		if slotsBusy() < numSlots {
			// Universe simbol yang mungkin dipegang: kandidat + slot + yatim,
			// supaya posisi lama (yatim OCO) ikut terhitung equity-nya.
			syms := append([]string{}, cands...)
			for s := range heldSymbols() {
				syms = append(syms, s)
			}
			for s := range orphanSnapshot() {
				syms = append(syms, s)
			}
			if eq := totalEquity(ctx, client, bal, syms); eq > bal {
				equity = eq
				perSlot = eq * fundsFactor() / numSlots
				if cap := bal * fundsFactor(); perSlot > cap {
					perSlot = cap
				}
			}
		}
		// Slot penuh: equity tidak dihitung ulang (hemat API) dan perSlot
		// tidak dipakai. Tampilkan equity lengkap terakhir yang segar
		// supaya log tidak berfluktuasi equity==saldo; sizing tetap aman
		// karena perSlot selalu dijepit ke saldo bebas di bawah.
		if slotsBusy() >= numSlots {
			if lg, ok := lastGoodEquityValue(); ok && lg > equity {
				equity = lg
			}
		}
		// Bagi cadangan cash ke semua slot yang start bersamaan di iterasi
		// ini: jepit per-slot ke bal*fundsFactor()/nStart, bukan ke seluruh
		// cash. Tanpa ini, saat N slot kosong sekaligus (mis. habis restart)
		// tiap slot memesan ~95% cash dan N-1 di antaranya gagal
		// "Insufficient funds" (22:09 WIB 2026-12-09: 15x dalam ~70 detik
		// pasca-restart; bot pulih sendiri, tapi order gagal sia-sia).
		// Kalau cuma 1 slot yang start, perilaku tidak berubah.
		if nStart := numSlots - slotsBusy(); nStart > 1 {
			if cap := bal * fundsFactor() / float64(nStart); perSlot > cap {
				perSlot = cap
			}
		}
		log.Printf("saldo %s=%.4f, equity=%.4f, per slot=%.4f, kandidat=%v", cfg.QuoteAsset, bal, equity, perSlot, cands)

		slotsMu.Lock()
		for i := range slots {
			if slots[i] != "" {
				continue
			}
			if cfg.Live && cfg.MaxCycles > 0 && cyclesStarted.Load() >= cfg.MaxCycles {
				break
			}
			pick, ok := nextFree(cands)
			if !ok {
				break
			}
			slots[i] = pick
			cyclesStarted.Add(1)
			go runSlot(ctx, client, i, pick, perSlot, cfg.MinNotional, !cfg.Live)
		}
		slotsMu.Unlock()

		sleepCtx(ctx, loopInterval)
	}
}

// sellWithRetry menjual sisa posisi sampai habis.
// floorPx: harga jual minimum (harga beli + profit minimum) — diteruskan ke sellPostOnly.
// deadline: kalau sudah lewat, jual sisa di harga pasar (sellMarket) supaya modal
// bebas walau untung tipis — jangan biarkan posisi diam terlalu lama.
// PENTING: kalau deadline diset, percobaan TIDAK dibatasi sellAttempts —
// ulangi terus sampai deadline. Kalau cuma 3x, jual yang gagal cepat karena
// timeout API akan dicatat yatim sebelum deadline sempat jalan (bug v3).
// Tanpa deadline (nol), perilaku lama: maksimal sellAttempts percobaan.
//
// BEDAKAN ERROR SEMENTARA vs PERMANEN (perbaikan 2026-12-03): error sementara
// (timeout API / deadline_exceeded) memang diulang sampai deadline. Tapi
// "Insufficient funds" adalah error PERMANEN — qty yang diminta lebih besar
// dari saldo asli (fee / posisi sudah terjual sebagian di tempat lain) —
// mengulang buta 173x hanya membanjiri API dan log tanpa hasil. Kalau saldo
// kurang: baca ulang saldo ASLI (baseBalance), koreksi sisa ke saldo itu,
// dan coba lagi. Kalau saldo sudah 0 atau 3x berturut-turut tetap kurang,
// menyerah dan catat yatim (jangan loop selamanya).
// Mengembalikan sisa yang masih belum terjual (0 jika sudah habis).
// sellWithRetry menjual sisa posisi sampai habis. Floor jual BERTAHAP
// (jual bertahap, 2026-12-03): dihitung dari harga beli + waktu sejak jual
// dimulai (stagedFloorPx) — 0..SELL_PROFIT_MIN menit floor profit adaptif
// (profitFloorBps: 8 bps saat BTC downtrend kuat 1 jam, 12 bps saat normal
// — dibaca sekali saat posisi dibuat, P5), lalu floor break-even 8 bps
// sampai deadline; lewat deadline jual pasar.
// Stop-loss: kalau postOnceUntilFilled mengembalikan errStopLoss (best bid
// jatuh > SELL_STOPLOSS_BPS di bawah harga beli), langsung jual pasar.
// buyPx "" (posisi yatim, harga beli tidak diketahui) -> tanpa floor dan
// tanpa stop-loss, sama seperti perilaku lama.
func sellWithRetry(ctx context.Context, client *polyester.Client, symbol string, want float64, dry bool, buyPx string, deadline time.Time, profitFloorBps float64) (float64, error) {
	remaining := want
	var err error
	attempt := 0
	insufCount := 0      // "Insufficient funds" berturut-turut
	rereadCount := 0     // berapa kali sudah baca ulang saldo asli
	stepRounded := false // qty sudah dibulatkan ke kelipatan step pair
	// Bulatkan ke bawah ke kelipatan step pair (katalog): qty saldo yatim /
	// hasil fill bisa lebih halus dari step pair (ARB step 0,1, saldo
	// 85,723780) — tanpa ini bursa menolak permanen dan retry mengulang
	// sampai deadline tanpa hasil. Toleransi relatif 1e-9: selisih di bawah
	// itu hanya galat float (qty sebenarnya sudah kelipatan step), jangan
	// dibulatkan/dilog.
	if rounded, ok := floorToStep(client, symbol, want); ok && want-rounded > 1e-9*math.Max(1.0, want) {
		if rounded < qtyEpsilon {
			log.Printf("[%s] jual menyerah: qty %.6f di bawah satu step pair, dicatat yatim", symbol, want)
			return want, errors.New("qty di bawah satu step pair")
		}
		log.Printf("[%s] jual: qty %.6f dibulatkan ke bawah ke kelipatan step jadi %.6f", symbol, want, rounded)
		remaining = rounded
		stepRounded = true
	}
	sellStart := time.Now() // awal jual, untuk floor bertahap
	// OCO (2026-12-09, DWI: tambah OCO seperti ICEBERG): kalau OCO aktif dan
	// harga beli diketahui, jual seluruh sisa via satu OCO (TakeProfit di
	// floor awal + StopLoss di buyPx-50bps, dikelola bursa). Jalur ini
	// menggantikan loop jual limit + stop-loss manual di bawah — satu leg
	// terisi, leg satunya batal otomatis. Kalau OCO gagal dibuat, jatuh ke
	// jalur lama supaya posisi tidak tertahan.
	if isOCOEnabled() && buyPx != "" && !deadline.IsZero() {
		floorPx := stagedFloorPxTick(buyPx, 0, profitFloorBps, tickSizeFor(client, symbol))
		rem, oerr := sellOCO(ctx, client, symbol, strconv.FormatFloat(remaining, 'f', qtyDecimals, 64), dry, floorPx, buyPx, deadline)
		if oerr == nil {
			return rem, nil
		}
		if errors.Is(oerr, errOCOTimeout) {
			// OCO sudah dibatalkan sellOCO saat deadline; lepas sisa di pasar.
			if rem < qtyEpsilon {
				return 0, nil
			}
			log.Printf("[%s] OCO timeout (%.0f menit), lepas sisa %.6f di harga pasar", symbol, sellTimeoutMin(), rem)
			soldStr, merr := sellMarket(ctx, client, symbol, strconv.FormatFloat(rem, 'f', qtyDecimals, 64), dry)
			if s, perr := strconv.ParseFloat(soldStr, 64); perr == nil && s > 0 {
				rem -= s
			}
			if merr == nil {
				return 0, nil
			}
			return rem, merr
		}
		// OCO gagal dibuat: jatuh ke jalur lama (loop di bawah).
		log.Printf("[%s] OCO gagal, pakai jalur jual lama: %v", symbol, oerr)
		remaining = rem
		if remaining < qtyEpsilon {
			return 0, nil
		}
	}
	for {
		attempt++
		if ctx.Err() != nil {
			return remaining, ctx.Err()
		}
		// Timeout: posisi terlalu lama tidak terjual di floor -> lepas di pasar.
		if !deadline.IsZero() && time.Now().After(deadline) && remaining >= qtyEpsilon {
			log.Printf("[%s] jual timeout (%.0f menit), lepas sisa %.6f di harga pasar", symbol, sellTimeoutMin(), remaining)
			soldStr, merr := sellMarket(ctx, client, symbol, strconv.FormatFloat(remaining, 'f', qtyDecimals, 64), dry)
			if s, perr := strconv.ParseFloat(soldStr, 64); perr == nil && s > 0 {
				remaining -= s
			}
			if merr == nil {
				return 0, nil
			}
			return remaining, merr
		}
		// Tanpa deadline: batasi percobaan ke sellAttempts (perilaku lama).
		// Dengan deadline: ulangi terus sampai deadline (jangan menyerah cepat).
		if deadline.IsZero() && attempt > sellAttempts {
			return remaining, err
		}
		// Floor bertahap: profit adaptif dulu, lalu break-even 8 bps.
		floorPx := stagedFloorPxTick(buyPx, time.Since(sellStart), profitFloorBps, tickSizeFor(client, symbol))
		octx, cancel := context.WithTimeout(ctx, orderTimeout)
		soldStr, e := sellPostOnly(octx, client, symbol, strconv.FormatFloat(remaining, 'f', qtyDecimals, 64), dry, floorPx, buyPx)
		cancel()
		// Stop-loss: bid jatuh > ambang -> jual pasar sekarang juga.
		if errors.Is(e, errStopLoss) && remaining >= qtyEpsilon {
			// soldStr = isi parsial order yang dibatalkan saat stop-loss
			// (sudah dicatat sellPostOnly); kurangi dulu supaya jual
			// pasar tidak memakai qty penuh -> Insufficient funds.
			if s, perr := strconv.ParseFloat(soldStr, 64); perr == nil && s > 0 {
				remaining -= s
			}
			if remaining < qtyEpsilon {
				return 0, nil
			}
			log.Printf("[%s] stop-loss terpicu, lepas sisa %.6f di harga pasar", symbol, remaining)
			soldStr, merr := sellMarket(ctx, client, symbol, strconv.FormatFloat(remaining, 'f', qtyDecimals, 64), dry)
			if s, perr := strconv.ParseFloat(soldStr, 64); perr == nil && s > 0 {
				remaining -= s
			}
			if merr == nil {
				return 0, nil
			}
			return remaining, merr
		}

		if s, perr := strconv.ParseFloat(soldStr, 64); perr == nil && s > 0 {
			remaining -= s
		}
		if e == nil {
			return 0, nil
		}
		err = e
		if remaining < qtyEpsilon {
			return 0, nil
		}
		// Error PERMANEN (saldo kurang): jangan ulang buta sampai deadline.
		// Baca ulang saldo asli, koreksi sisa, batasi 3x berturut-turut.
		if isInsufficientFundsErr(e) {
			if rereadCount >= 3 {
				log.Printf("[%s] jual menyerah: saldo kurang 3x baca ulang, sisa %.6f dicatat yatim", symbol, remaining)
				return remaining, e
			}
			rereadCount++
			actual, berr := baseBalanceStable(ctx, client, symbol, remaining)
			if berr != nil {
				insufCount++
				log.Printf("[%s] jual percobaan %d gagal (saldo kurang), baca ulang saldo gagal: %v", symbol, attempt, berr)
				if insufCount >= 3 {
					return remaining, e
				}
				sleepCtx(ctx, loopInterval)
				continue
			}
			if actual < qtyEpsilon {
				log.Printf("[%s] jual menyerah: saldo asli sudah 0, sisa %.6f dicatat yatim", symbol, remaining)
				return remaining, e
			}
			if actual < remaining {
				log.Printf("[%s] jual: saldo asli %.6f < sisa %.6f, koreksi qty jual", symbol, actual, remaining)
				remaining = actual
				insufCount = 0
				continue
			}
			// Saldo cukup tapi tetap ditolak (balapan dengan order lain?).
			insufCount++
			log.Printf("[%s] jual percobaan %d gagal (saldo kurang, ke-%d): %v", symbol, attempt, insufCount, e)
			if insufCount >= 3 {
				return remaining, e
			}
			sleepCtx(ctx, loopInterval)
			continue
		}
		// Error PERMANEN (qty/notional di bawah minimum pair): tidak akan
		// pernah berhasil diulang — sisa adalah debu. Menyerah sekarang
		// dan catat yatim (relist melewati debu di bawah MIN_ORDER);
		// tanpa ini loop mengulang sampai deadline (100+ percobaan gagal).
		if isBelowMinimumErr(e) {
			log.Printf("[%s] jual menyerah: qty di bawah minimum pair (debu permanen), sisa %.6f dicatat yatim", symbol, remaining)
			return remaining, e
		}
		// Error PERMANEN (pair cancel-only): bursa menolak order baru
		// selama mode ini, termasuk jual pasar saat deadline — mengulang
		// sampai deadline hanya membanjiri API/log (USDC-USDT 2026-12-17:
		// 100+ percobaan gagal dalam 15 menit). Menyerah sekarang dan
		// catat yatim; relist yatim mencoba lagi tiap 60 detik dan
		// otomatis menjual begitu pair dibuka lagi.
		if isCancelOnlyErr(e) {
			log.Printf("[%s] jual menyerah: pair cancel-only, sisa %.6f dicatat yatim (relist coba lagi berkala)", symbol, remaining)
			return remaining, e
		}
		// Error PERMANEN (qty tidak kelipatan step pair): bulatkan sisa ke
		// bawah ke kelipatan step lalu coba lagi; kalau sudah dibulatkan
		// tapi tetap ditolak, menyerah (jangan loop sampai deadline).
		if isStepSizeErr(e) {
			if stepRounded {
				log.Printf("[%s] jual menyerah: qty tetap ditolak step pair setelah dibulatkan, sisa %.6f dicatat yatim", symbol, remaining)
				return remaining, e
			}
			stepRounded = true
			rounded, ok := floorToStep(client, symbol, remaining)
			if !ok || rounded >= remaining || rounded < qtyEpsilon {
				log.Printf("[%s] jual menyerah: qty tidak kelipatan step pair dan tidak bisa dibulatkan, sisa %.6f dicatat yatim", symbol, remaining)
				return remaining, e
			}
			log.Printf("[%s] jual: qty %.6f dibulatkan ke bawah ke kelipatan step jadi %.6f", symbol, remaining, rounded)
			remaining = rounded
			sleepCtx(ctx, loopInterval)
			continue
		}
		// Error sementara (timeout API dsb.): reset hitungan saldo kurang,
		// ulangi sampai deadline seperti sebelumnya. Khusus 403 (blokir
		// Cloudflare) backoff 60 detik: retry 5 detik menjaga blokir
		// tetap hidup (2026-12-20, 250+ request/menit saat terblokir).
		insufCount = 0
		log.Printf("[%s] jual percobaan %d gagal, sisa %.6f: %v", symbol, attempt, remaining, e)
		if isForbiddenErr(e) {
			sleepCtx(ctx, 60*time.Second)
		} else {
			sleepCtx(ctx, loopInterval)
		}
	}
}

// runSlot menjalankan satu siklus: screening dulu (baca orderbook SEKALI,
// kembalikan bid), lalu hitung ukuran dari bid itu, beli, jual, kosongkan slot.
// Mode beli: normal (momentum naik), dip-buy (jatuh tajam + pasar jatuh),
// atau dislokasi (ask >= ambang di bawah index, beli maker di bawah index).
func runSlot(ctx context.Context, client *polyester.Client, idx int, symbol string, perSlot, minNotional float64, dry bool) {
	defer clearSlot(idx)

	// Screening arah: spread, imbalance, momentum 5 menit, filter index,
	// mode dip / dislokasi. Sekaligus dapat harga bid (+ harga beli maker
	// untuk mode dislokasi).
	scr := checkDirection(ctx, client, symbol, perSlot)
	if !scr.ok {
		log.Printf("[%s] screening tolak: %s", symbol, scr.reason)
		setCooldown(symbol, skipCooldown)
		cyclesStarted.Add(-1)
		return
	}
	isDip := scr.isDip
	isDisloc := scr.isDislocation

	qty, ok := sizeFor(symbol, scr.bid, perSlot, minNotional)
	if !ok {
		setCooldown(symbol, skipCooldown)
		cyclesStarted.Add(-1)
		return
	}
	// Batasi posisi dip-buy (maks MAX_DIP_SLOTS, 2) / dislokasi (maks 1 slot)
	// dengan klaim ATOMIK — cek + tandai dalam satu kunci. Kalau dicek dan
	// ditandai terpisah, dua slot yang screening bersamaan bisa sama-sama
	// lolos dan batas dilanggar (terjadi di uji dry-run: 2 slot dislokasi
	// jalan bersamaan).
	if isDip && !tryClaimDipSlot(idx) {
		log.Printf("[%s] dip-buy ditahan: sudah ada %d slot dip aktif (maks %d)", symbol, dipSlotsActive(), maxDipSlots())
		setCooldown(symbol, skipCooldown)
		cyclesStarted.Add(-1)
		return
	}
	if isDisloc && !tryClaimDislocationSlot(idx) {
		log.Printf("[%s] dislokasi ditahan: sudah ada %d slot dislokasi aktif (maks %d)", symbol, dislocationSlotsActive(), maxDislocationSlots())
		setCooldown(symbol, skipCooldown)
		cyclesStarted.Add(-1)
		return
	}

	mode := "normal"
	if isDisloc {
		mode = "dislokasi"
	} else if isDip {
		mode = "dip-buy"
	}
	log.Printf("[%s] slot %d mulai (%s): beli %s (modal ~%.2f)", symbol, idx, mode, qty, perSlot)

	// Baseline saldo base untuk circuit breaker ghost-fill (breaker.go):
	// sesudah buy filled, saldo BEBAS (saldo - sell terbuka) harus
	// bertambah sesuai qty fill; sell lama yang terisi bersamaan tidak
	// boleh terbaca sebagai kredit hilang (BONK 2026-12-17 10:18 UTC).
	baseBefore, sellBefore := -1.0, -1.0
	if !dry {
		if v, berr := baseBalance(ctx, client, symbol); berr == nil {
			baseBefore = v
		}
		if v, serr := openSellLeavesQty(ctx, client, symbol); serr == nil {
			sellBefore = v
		}
	}

	buyCtx, cancelBuy := context.WithTimeout(ctx, orderTimeout)
	var filled, buyPx string
	var buyErr error
	usedPOV := buyRoutePOV(isPOVEnabled(), isMixEnabled(), isDip, isDisloc)
	if usedPOV {
		filled, buyPx, buyErr = buyPOV(buyCtx, client, symbol, qty, dry, scr.dislocationPx)
		// MIX fallback: POV tanpa isi sama sekali -> sekali coba maker
		// dengan sisa waktu beli supaya slot tidak kosong percuma.
		if povFallbackToMaker(isMixEnabled(), usedPOV, filled, buyErr) && buyCtx.Err() == nil {
			log.Printf("[%s] MIX fallback: POV tanpa isi, coba beli maker post-only", symbol)
			filled, buyPx, buyErr = buyPostOnly(buyCtx, client, symbol, qty, dry, scr.dislocationPx)
		}
	} else {
		if isMixEnabled() && isPOVEnabled() {
			log.Printf("[%s] MIX routing: slot %s beli maker post-only (harga keunggulan mode ini)", symbol, mode)
		}
		filled, buyPx, buyErr = buyPostOnly(buyCtx, client, symbol, qty, dry, scr.dislocationPx)
	}
	cancelBuy()

	fillF, perr := strconv.ParseFloat(filled, 64)
	hasFill := perr == nil && fillF > 0

	if buyErr != nil {
		log.Printf("[%s] beli gagal: %v (terisi: %q)", symbol, buyErr, filled)
		if !hasFill {
			setCooldown(symbol, skipCooldown)
			cyclesStarted.Add(-1)
			return
		}
	} else if !hasFill {
		log.Printf("[%s] beli selesai tanpa isi (%q), jual dilewati", symbol, filled)
		setCooldown(symbol, skipCooldown)
		cyclesStarted.Add(-1)
		return
	}

	// Circuit breaker ghost-fill: buy filled tetapi saldo base tidak
	// bertambah sesuai qty -> blacklist pair, catat yatim (relist menjual
	// bila settlement akhirnya masuk), jangan coba jual saldo hantu.
	if !dry && !verifyBuyCredit(ctx, client, symbol, baseBefore, sellBefore, fillF) {
		blacklistPair(symbol, "ghost-fill: buy filled tanpa kredit saldo base")
		recordOrphan(symbol, fillF)
		return
	}

	// Jual bertahap: floor adaptif (P5, 0-10 mnt: 8 bps saat BTC downtrend
	// kuat 1 jam, 12 bps saat normal) -> break-even 8 bps (10-20 mnt)
	// -> jual pasar (>20 mnt); stop-loss -50 bps. Floor tahap 1 dibaca
	// SEKALI di sini saat posisi dibuat, lalu diteruskan ke sellWithRetry
	// supaya tidak berubah di tengah jalan kalau rezim berbalik.
	profitFloor := adaptiveProfitFloorBps(ctx, client)
	log.Printf("[%s] beli terisi %s @%s, jual bertahap (floor awal %s, %.2f bps)", symbol, filled, buyPx, floorPriceBpsTick(buyPx, profitFloor, tickSizeFor(client, symbol)), profitFloor)

	// Batas waktu jual: kalau posisi tidak terjual di floor dalam
	// SELL_TIMEOUT_MIN menit, lepas di harga pasar supaya modal bebas.
	var deadline time.Time
	if sellTimeoutMin() > 0 {
		deadline = time.Now().Add(time.Duration(sellTimeoutMin()) * time.Minute)
	}
	remaining, err := sellWithRetry(ctx, client, symbol, fillF, dry, buyPx, deadline, profitFloor)
	if err != nil {
		recordOrphan(symbol, remaining)
		log.Printf("[%s] jual gagal total, sisa %.6f dicatat sebagai yatim: %v", symbol, remaining, err)
		return
	}
	log.Printf("[%s] siklus selesai", symbol)
}
