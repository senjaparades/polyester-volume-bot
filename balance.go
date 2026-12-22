package main

// balance.go: saldo Trading untuk aset quote. Mengikuti pola balance.go bot lama.
//
// Yang sudah terverifikasi dari go doc:
//   c.Catalogs.LedgerIDForAsset(symbol) *uint32
//     nil = katalog belum siap atau aset tidak dikenal. Panggil WaitForFundingCatalog dulu.
//   c.Balances.List(ctx, account, subAccountID) (models.BalancesList, error)
//   models.AssetBalance.AssetID uint32, Trading string (skala ledger)
//   codecs.FormatLedgerU128(nilai, codecs.LedgerScale) -> string desimal

import (
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func quoteAsset() string {
	if v := strings.ToUpper(strings.TrimSpace(os.Getenv("QUOTE_ASSET"))); v != "" {
		return v
	}
	return "USDT"
}

// ledgerIDFor mengembalikan id ledger untuk nama aset.
// ok=false jika katalog belum siap atau aset tidak dikenal.
func ledgerIDFor(c *polyester.Client, asset string) (uint32, bool) {
	p := c.Catalogs.LedgerIDForAsset(asset)
	if p == nil {
		return 0, false
	}
	return *p, true
}

// Cache dana USDT yang tertahan di open BUY order (di-refresh maks 30 detik
// sekali) supaya freeQuoteBalance tidak memanggil ListOpen tiap 5 detik.
var (
	reservedMu  sync.Mutex
	reservedAt  time.Time
	reservedVal float64
)

// reservedBuyQuote menghitung total nilai quote (USDT) yang tertahan di open
// BUY order. Dana ini sudah dipesan bursa dan tidak bisa dipakai beli lagi,
// walau masih tampil di saldo Trading. Gagal baca -> kembalikan 0 (fail-open:
// pakai saldo apa adanya, jangan menghentikan trading).
func reservedBuyQuote(ctx context.Context, c *polyester.Client) float64 {
	reservedMu.Lock()
	defer reservedMu.Unlock()
	if time.Since(reservedAt) < 30*time.Second {
		return reservedVal
	}
	quote := quoteAsset()
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	orders, err := c.Orders.ListOpen(kctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Printf("saldo: baca open order gagal (%v), pakai cadangan 0", err)
		return reservedVal
	}
	total := 0.0
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "buy") {
			continue
		}
		sym := ""
		if s := c.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sym = *s
		}
		if !strings.HasSuffix(strings.ToUpper(sym), "-"+quote) {
			continue
		}
		qtyStr, qerr := o.LeavesQty.Format()
		pxStr := o.Price.Format()
		if qerr != nil {
			continue
		}
		qty, e1 := strconv.ParseFloat(strings.TrimSpace(qtyStr), 64)
		px, e2 := strconv.ParseFloat(strings.TrimSpace(pxStr), 64)
		if e1 != nil || e2 != nil || qty <= 0 || px <= 0 {
			continue
		}
		total += qty * px
	}
	reservedAt = time.Now()
	reservedVal = total
	return total
}

// freeQuoteFromBalance mengembalikan saldo quote yang benar-benar bisa
// dipakai beli dari satu baris saldo, plus penanda apakah field Available
// ada. Available adalah kebenaran bursa: Trading mencakup Reserved, dan
// Reserved bisa tertahan TANPA open order yang terlihat (2026-12-17
// 04:48 UTC: USDT trading=1289.63, reserved=983.99, available=305.65,
// open order hanya 4 sell; memakai Trading membuat slot bebas mencoba
// beli ~981 tiap ~6 detik dan gagal "Insufficient funds" 70x/15 menit).
// Available kosong (respons lama) -> fallback Trading, dan pemanggil
// mengurangi dana open BUY seperti perilaku semula.
func freeQuoteFromBalance(b models.AssetBalance) (float64, bool, error) {
	raw := b.Available
	hasAvailable := strings.TrimSpace(raw) != ""
	if !hasAvailable {
		raw = b.Trading
	}
	s, err := codecs.FormatLedgerU128(raw, codecs.LedgerScale)
	if err != nil {
		return 0, hasAvailable, err
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, hasAvailable, fmt.Errorf("parse saldo quote (%q): %v", s, err)
	}
	if v < 0 {
		v = 0
	}
	return v, hasAvailable, nil
}

// freeQuoteBalance mengembalikan saldo aset quote yang BENAR-BENAR bebas:
// field Available bursa bila ada (sudah mengecualikan semua Reserved,
// termasuk yang tidak terlihat sebagai open order). Tanpa Available,
// fallback saldo Trading dikurangi dana open BUY order. Negatif -> 0.
func freeQuoteBalance(ctx context.Context, c *polyester.Client) (float64, error) {
	if err := c.WaitForFundingCatalog(ctx); err != nil {
		return 0, err
	}
	asset := quoteAsset()
	id, ok := ledgerIDFor(c, asset)
	if !ok {
		return 0, fmt.Errorf("aset %s tidak dikenal katalog", asset)
	}

	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		return 0, err
	}
	for _, b := range res.Balances {
		if b.AssetID != id {
			continue
		}
		v, hasAvailable, err := freeQuoteFromBalance(b)
		if err != nil {
			return 0, fmt.Errorf("format saldo %s: %w", asset, err)
		}
		// Available sudah mengecualikan Reserved open BUY; menguranginya
		// lagi akan menghitung dana tertahan dua kali. Pengurangan open
		// BUY hanya untuk fallback Trading tanpa field Available.
		if !hasAvailable {
			if reserved := reservedBuyQuote(ctx, c); reserved > 0 {
				v -= reserved
				if v < 0 {
					v = 0
				}
			}
		}
		return v, nil
	}
	return 0, nil // belum ada saldo trading untuk aset ini
}

// baseBalance mengembalikan saldo Trading aset base sebuah pair ("LTC-USDT" -> LTC).
// Dipakai saat jual gagal "Insufficient funds": baca ulang saldo ASLI supaya
// qty jual dikoreksi ke yang benar-benar dimiliki, bukan diulang buta.
// Mengembalikan 0, nil kalau aset tidak punya saldo (bukan error).
func baseBalance(ctx context.Context, c *polyester.Client, symbol string) (float64, error) {
	if err := c.WaitForFundingCatalog(ctx); err != nil {
		return 0, err
	}
	base := symbol
	if i := strings.Index(symbol, "-"); i > 0 {
		base = symbol[:i]
	}
	id, ok := ledgerIDFor(c, base)
	if !ok {
		return 0, fmt.Errorf("aset %s tidak dikenal katalog", base)
	}
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		return 0, err
	}
	for _, b := range res.Balances {
		if b.AssetID != id {
			continue
		}
		str, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			return 0, ferr
		}
		v, perr := strconv.ParseFloat(strings.TrimSpace(str), 64)
		if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, fmt.Errorf("parse saldo %s (%q): %v", base, str, perr)
		}
		if v < 0 {
			v = 0
		}
		return v, nil
	}
	return 0, nil
}

// baseBalanceStable membaca saldo base untuk koreksi qty jual setelah
// "Insufficient funds", dengan perlindungan terhadap bacaan basi tepat
// setelah buy terisi: kredit hasil buy kadang belum masuk ke saldo
// Trading saat sell pertama dipasang, sehingga baseBalance mengembalikan
// hanya debu lama (mis. ETH 2026-12-12 08:43 UTC: buy 0,625528 terisi,
// saldo terbaca 0,005522, qty jual dikoreksi ke debu itu dan posisi
// utama ~$913 jadi yatim sampai sell debu selesai + relist menjualnya
// tanpa floor). Koreksi kecil (fee/parsial) tetap diterima dari satu
// bacaan; bacaan drastis (<50% sisa) dibaca ulang maks 3x jeda 2 detik
// dan nilai terbesar yang dipakai. Posisi hantu asli (saldo memang
// kecil/0) hanya tertunda ~6 detik sebelum koreksi diterima.
func baseBalanceStable(ctx context.Context, c *polyester.Client, symbol string, remaining float64) (float64, error) {
	actual, err := baseBalance(ctx, c, symbol)
	if err != nil || remaining <= 0 || actual >= remaining*0.5 {
		return actual, err
	}
	best := actual
	for i := 0; i < 3; i++ {
		sleepCtx(ctx, 2*time.Second)
		if ctx.Err() != nil {
			break
		}
		v, verr := baseBalance(ctx, c, symbol)
		if verr != nil {
			continue
		}
		if v > best {
			best = v
		}
		if best >= remaining*0.5 {
			break
		}
	}
	if best > actual {
		log.Printf("[%s] saldo asli naik setelah baca ulang: %.6f -> %.6f (sisa %.6f), bacaan pertama basi", symbol, actual, best, remaining)
	}
	return best, nil
}

// Cache equity terakhir yang terhitung LENGKAP (semua posisi berhasil
// dinilai) — dipakai sebagai fallback saat API testnet lambat/error.
// totalEquity yang gagal baca saldo/harga diam-diam mengembalikan cash
// saja / sebagian posisi, membuat per-slot mengecil drastis dan buy
// terlewat (terjadi 2026-12-09: 160/299 sampel equity==cash dalam 30
// menit saat api.testnet.polyester.com timeout berulang, plus sampel
// parsial 1973/2437/3318 vs equity benar ~3680). Cache cuma dipakai
// bila masih segar (<= 5 menit); kalau sudah basi, perilaku lama yang
// dipakai (lebih baik daripada equity basi).
var (
	equityMu       sync.Mutex
	lastGoodEquity float64
	lastGoodAt     time.Time
)

func lastGoodEquityValue() (float64, bool) {
	equityMu.Lock()
	defer equityMu.Unlock()
	if lastGoodEquity <= 0 || time.Since(lastGoodAt) > 5*time.Minute {
		return 0, false
	}
	return lastGoodEquity, true
}

func setLastGoodEquity(v float64) {
	equityMu.Lock()
	defer equityMu.Unlock()
	lastGoodEquity = v
	lastGoodAt = time.Now()
}

// totalEquity menghitung total equity: saldo quote bebas + quote yang
// tertahan di open BUY + nilai posisi yang sedang dipegang, dinilai
// dengan best bid. Reserved ghost-fill tanpa open order TIDAK dihitung:
// freeQuote memakai Available (mengecualikan semua Reserved) dan yang
// ditambahkan kembali hanya reservasi open BUY yang terlihat. Tanpa
// tambahan open BUY ini equity understated sebesar nilai buy terbuka
// (2026-12-17 23:10 WIB: HYPE buy ~$226 tidak terhitung, per-slot
// ~$305 padahal equity bebas sebenarnya ~$1.834 -> per-slot ~$348).
// PENTING: posisi dibaca dari SALDO BOURSA LANGSUNG (satu panggilan
// Balances.List), bukan dari state slot/yatim internal bot. Versi pertama
// (2026-12-09 05:06) hanya melihat slot aktif + yatim — setelah restart,
// slot kosong dan posisi OCO lama tidak tercatat sebagai yatim (relistOrphans
// sengaja melewatinya karena sudah punya sell), sehingga equity dihitung
// sama dengan cash dan bot membeli posisi baru di atas 5 posisi lama
// (9 posisi sekaligus, cash tinggal $38). Dengan baca saldo langsung,
// posisi lama tetap terhitung walau bot baru restart.
// symbols: universe pair yang mungkin dipegang (kandidat + slot + yatim) —
// dipakai untuk memetakan assetID ke pair; aset di luar universe dilewati.
// Kalau Balances.List gagal, atau harga salah satu posisi gagal dibaca,
// dipakai equity lengkap terakhir yang masih segar (<= 5 menit) supaya
// per-slot tidak jatuh ke cash saja — gagal baca TIDAK BOLEH diam-diam
// jadi angka kecil. Kalau tidak ada cache segar, baru dipakai nilai
// parsial seperti dulu (dan dicatat di log).
func totalEquity(ctx context.Context, c *polyester.Client, freeQuote float64, symbols []string) float64 {
	if err := c.WaitForFundingCatalog(ctx); err != nil {
		if lg, ok := lastGoodEquityValue(); ok {
			log.Printf("equity: katalog belum siap (%v), pakai equity terakhir %.4f", err, lg)
			return lg
		}
		return freeQuote
	}
	// Peta assetID -> pair, dari universe simbol yang diberikan.
	idToSym := map[uint32]string{}
	for _, sym := range symbols {
		base := sym
		if i := strings.Index(sym, "-"); i > 0 {
			base = sym[:i]
		}
		if id, ok := ledgerIDFor(c, base); ok {
			idToSym[id] = sym
		}
	}
	quoteID, _ := ledgerIDFor(c, quoteAsset())
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		if lg, ok := lastGoodEquityValue(); ok {
			log.Printf("equity: baca saldo gagal (%v), pakai equity terakhir %.4f", err, lg)
			return lg
		}
		log.Printf("equity: baca saldo gagal (%v), tanpa cache segar, pakai cash %.4f", err, freeQuote)
		return freeQuote
	}
	total := freeQuote + reservedBuyQuote(ctx, c)
	skipped := []string{}
	nHeld := 0   // posisi (saldo > 0, aset dikenal) yang harus dinilai
	nValued := 0 // posisi yang berhasil dinilai
	for _, b := range res.Balances {
		if b.AssetID == quoteID {
			continue
		}
		sym, ok := idToSym[b.AssetID]
		if !ok {
			continue
		}
		s, err := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if err != nil {
			continue
		}
		qty, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil || qty <= 0 {
			continue
		}
		nHeld++
		bid, _, err := bestBidAsk(ctx, c, sym)
		if err != nil {
			skipped = append(skipped, sym)
			continue
		}
		px, err := strconv.ParseFloat(strings.TrimSpace(bid), 64)
		if err != nil || px <= 0 {
			skipped = append(skipped, sym)
			continue
		}
		nValued++
		total += qty * px
	}
	if len(skipped) > 0 || nValued < nHeld {
		// Ada posisi yang tidak ternilai: jangan pakai total parsial
		// sebagai "equity terakhir yang bagus" (cache keracunan) dan
		// jangan pakai total parsial kalau ada cache segar.
		if lg, ok := lastGoodEquityValue(); ok {
			log.Printf("equity: %d/%d posisi ternilai (gagal: %v), pakai equity terakhir %.4f (parsial %.4f diabaikan)", nValued, nHeld, skipped, lg, total)
			return lg
		}
		log.Printf("equity: %d/%d posisi ternilai (gagal: %v), tanpa cache segar, pakai parsial %.4f", nValued, nHeld, skipped, total)
		return total
	}
	setLastGoodEquity(total)
	return total
}

// logBalances mencatat saldo Trading semua aset, untuk dicocokkan dengan aplikasi Polyester.
func logBalances(ctx context.Context, c *polyester.Client) error {
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		return err
	}
	for _, b := range res.Balances {
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			s = "?"
		}
		log.Printf("saldo asset_id=%d trading=%s", b.AssetID, s)
	}
	return nil
}
