package main

// orders.go: beli dan jual limit post-only dengan harga terhitung dari pricing.go.
//
// Status order dibaca lewat REST Orders.Get (sudah terbukti di tes fill dan batal).
// Stream tidak dipakai untuk keputusan, karena pengirimannya per ClientOrderID belum diuji.
//
// Buy: post-only di targetOrderPrice("buy", bid, ask). Setelah buyRepriceAfter belum terminal
//      -> cek harga target baru: kalau sama atau perubahannya di bawah ambang minimum,
//      pertahankan antrean; kalau berubah signifikan, batal lalu cek isi.
//      Kalau ada isi (penuh atau sebagian) -> kembalikan qty terisi. Kalau tidak -> pasang ulang.
// Sell: sama, di targetOrderPrice("sell", bid, ask) dengan sellRepriceAfter. Sisa yang belum terjual diulang sampai habis.
//
// Perubahan: pembatalan dan pembacaan status setelah timeout memakai konteks terpisah
// (context.WithoutCancel) agar order tidak tertinggal aktif di bursa. sellPostOnly
// mengembalikan jumlah yang sudah terjual meski gagal di tengah jalan. Dukungan native
// iceberg (DisplayQty) dapat dinyalakan/matikan lewat saklar icebergEnabled serta
// dilengkapi ambang batas reprice untuk mengurangi cancel berlebih.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

const (
	buyRepriceAfter  = 25 * time.Second
	sellRepriceAfter = 45 * time.Second
	// terminalWait 30s (dulu 10s): saat API lambat, satu baca order bisa
	// makan >5s; 10s hanya muat ~2x percobaan baca yang gagal semua, lalu
	// bot menyerah ("status akhir belum terminal") dan mengulang jual dari
	// awal -> loop percobaan + Insufficient funds. 30s memberi cukup
	// percobaan baca supaya status terminal terkonfirmasi (2026-12-04).
	terminalWait        = 30 * time.Second
	pollEvery           = time.Second
	maxReprices         = 20
	qtyEpsilon          = 5e-7 // batas toleransi sisa sangat kecil (setara 6 desimal)
	icebergDisplayParts = 4    // tampilkan ~1/4 dari total qty di orderbook saat iceberg aktif
	minRepriceDeltaBps  = 5.0  // minimal perubahan harga 0.05% (5.0 bps) sebelum membatalkan order
)

var (
	clientOrderSeq atomic.Uint64
	icebergEnabled atomic.Bool
	ocoEnabled     atomic.Bool
)

func setIcebergEnabled(enabled bool) {
	icebergEnabled.Store(enabled)
}

func isIcebergEnabled() bool {
	return icebergEnabled.Load()
}

// OCO (2026-12-09, DWI: tambah OCO seperti ICEBERG): saklar OCO, pola sama
// seperti ICEBERG — env OCO=1 mengaktifkan, default 0 (nonaktif). Saat aktif,
// jual posisi memakai satu OCO (TakeProfit + StopLoss) yang dikelola bursa,
// bukan jual limit + stop-loss manual bot.
func setOCOEnabled(enabled bool) {
	ocoEnabled.Store(enabled)
}

func isOCOEnabled() bool {
	return ocoEnabled.Load()
}

func calcIcebergDisplayQty(symbol, qtyDec string) (*models.QtyInput, string) {
	if !isIcebergEnabled() {
		return nil, ""
	}

	total, err := strconv.ParseFloat(strings.TrimSpace(qtyDec), 64)
	if err != nil || total <= 0 {
		return nil, ""
	}

	dec := getQtyDecimals(symbol)
	minStep := math.Pow(10, -float64(dec))
	totalSteps := math.Round(total / minStep)
	if totalSteps < 2 {
		return nil, ""
	}

	minPctSteps := math.Ceil(totalSteps / 100.0)
	minRequired := math.Max(minStep, minPctSteps*minStep)

	rawDisp := total / float64(icebergDisplayParts)
	if rawDisp < minRequired {
		rawDisp = minRequired
	}

	// Bulatkan ke bawah ke kelipatan step pair agar tidak melewati batas maupun total qty.
	steps := math.Floor(rawDisp / minStep)
	if steps < 1 || steps >= totalSteps {
		return nil, ""
	}

	dispVal := steps * minStep
	if dispVal <= 0 || dispVal >= total {
		return nil, ""
	}

	dispStr := formatQtyWithDec(dispVal, dec)
	parsedDisp, perr := strconv.ParseFloat(dispStr, 64)
	if perr != nil || parsedDisp <= 0 || parsedDisp >= total || dispStr == strings.TrimSpace(qtyDec) {
		return nil, ""
	}

	q := models.QtyFromDecimal(dispStr)
	return &q, dispStr
}

func shouldReprice(curPxStr, nextPxStr string) bool {
	curStr := strings.TrimSpace(curPxStr)
	nextStr := strings.TrimSpace(nextPxStr)
	if nextStr == "" || nextStr == curStr {
		return false
	}

	curPx, err1 := strconv.ParseFloat(curStr, 64)
	nextPx, err2 := strconv.ParseFloat(nextStr, 64)
	if err1 != nil || err2 != nil || curPx <= 0 || nextPx <= 0 {
		return true
	}

	diffBps := math.Abs(nextPx-curPx) / curPx * 10000.0
	return diffBps >= minRepriceDeltaBps
}

func repriceTimeout(side string) time.Duration {
	if strings.EqualFold(side, "sell") {
		return sellRepriceAfter
	}
	return buyRepriceAfter
}

// bestBidAsk mengembalikan harga bid tertinggi dan ask terendah sebagai string desimal.
func bestBidAsk(ctx context.Context, c *polyester.Client, symbol string) (bid, ask string, err error) {
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	book, err := c.Orderbook.Get(kctx, symbol, 0)
	if err != nil {
		return "", "", err
	}
	if !book.Available {
		return "", "", fmt.Errorf("orderbook %s belum tersedia", symbol)
	}
	if len(book.Bids) == 0 || len(book.Asks) == 0 {
		return "", "", fmt.Errorf("orderbook %s kosong di salah satu sisi", symbol)
	}

	var bestBid, bestAsk *models.OrderbookLevel
	for i := range book.Bids {
		l := &book.Bids[i]
		if bestBid == nil || l.Price.Ticks() > bestBid.Price.Ticks() {
			bestBid = l
		}
	}
	for i := range book.Asks {
		l := &book.Asks[i]
		if bestAsk == nil || l.Price.Ticks() < bestAsk.Price.Ticks() {
			bestAsk = l
		}
	}
	return bestBid.Price.Format(), bestAsk.Price.Format(), nil
}

// getOrder membaca order berdasarkan ID order server (bukan client order ID).
// OrderKeyByID jauh lebih cepat daripada OrderKeyByClientID (terukur: 200-300 ms
// vs 700-1450 ms) — lookup by client ID yang lambat inilah penyebab
// "deadline_exceeded" berulang saat bot mem-poll status order tiap detik.
// Timeout baca 15s (dulu 5s): saat API lambat / antrean baca bot menumpuk,
// respons bisa >5s padahal endpoint-nya sehat (probe langsung: 0,5-1,4s).
// Baca yang gagal memicu "status akhir belum terminal" -> loop ulang jual
// (percobaan 10x) + badai Insufficient funds (2026-12-04). Dalam kondisi
// normal baca selesai <2s, jadi timeout lebih panjang tidak mengubah perilaku.
func getOrder(ctx context.Context, c *polyester.Client, orderID string) (models.Order, error) {
	gctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	d, err := c.Orders.Get(gctx, nil, models.OrderKeyByID(orderID), nil, false, false)
	if err != nil {
		return models.Order{}, err
	}
	if d.Order == nil {
		return models.Order{}, fmt.Errorf("order %s tidak ditemukan", orderID)
	}
	return *d.Order, nil
}

// cancelOrder membatalkan order berdasarkan ID order server.
func cancelOrder(ctx context.Context, c *polyester.Client, symbol, orderID string) error {
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sym := symbol
	_, err := c.Orders.Cancel(kctx, nil, models.OrderKeyByID(orderID), &sym, nil, nil)
	if err != nil {
		return fmt.Errorf("batal %s: %w", orderID, err)
	}
	return nil
}

// placePostOnly memasang limit post-only. dryRun=true hanya mencatat.
// Mengembalikan ID order server (res.OrderID) — dipakai untuk poll/batal
// via OrderKeyByID yang jauh lebih cepat daripada lookup by client ID.
// Dry-run mengembalikan client order ID (tidak ada order sungguhan).
func placePostOnly(ctx context.Context, c *polyester.Client, symbol, side, qtyDec, priceDec string, dryRun bool) (string, error) {
	seq := clientOrderSeq.Add(1)
	cid := fmt.Sprintf("slot-%s-%d-%d", side, time.Now().UnixNano(), seq)
	displayQty, displayStr := calcIcebergDisplayQty(symbol, qtyDec)

	if dryRun {
		if displayQty != nil {
			log.Printf("DRY-RUN %s post-only [ICEBERG disp=%s]: %s qty=%s harga=%s", side, displayStr, symbol, qtyDec, priceDec)
		} else {
			log.Printf("DRY-RUN %s post-only [PLAIN]: %s qty=%s harga=%s", side, symbol, qtyDec, priceDec)
		}
		return cid, nil
	}

	sym := symbol
	tif := "gtc"
	price := models.PriceFromDecimal(priceDec)
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	res, err := c.Orders.Create(kctx, models.CreateOrderRequest{
		Symbol:        &sym,
		Side:          side,
		OrderType:     "limit",
		TIF:           &tif,
		Qty:           models.QtyFromDecimal(qtyDec),
		DisplayQty:    displayQty,
		Price:         &price,
		PostOnly:      true,
		ClientOrderID: &cid,
	}, nil)
	if err != nil {
		return "", fmt.Errorf("pasang %s %s: %w", side, symbol, err)
	}
	if displayQty != nil {
		log.Printf("order %s terkirim [ICEBERG disp=%s]: %s qty=%s harga=%s oid=%s", side, displayStr, symbol, qtyDec, priceDec, res.OrderID)
	} else {
		log.Printf("order %s terkirim [PLAIN]: %s qty=%s harga=%s oid=%s", side, symbol, qtyDec, priceDec, res.OrderID)
	}
	return res.OrderID, nil
}

// findPlacedOrder mencari order terbuka yang cocok dengan percobaan pasang yang
// baru saja gagal. Dipakai saat hasil pasang AMBIGU (mis. deadline_exceeded:
// request mungkin sudah diterima exchange walau responsnya hilang, sehingga
// pemanggil tidak tahu order sudah terpasang atau belum).
// Order dicocokkan berdasarkan simbol + side + prefix client ID bot
// ("slot-<side>-") + qty yang sama persis, supaya tidak salah mengambil order
// lain. ListOpen dipaginasi penuh (limit 100) supaya tidak ketinggalan halaman.
// Mengembalikan oid order yang ditemukan, atau "" bila tidak ada.
func findPlacedOrder(ctx context.Context, c *polyester.Client, symbol, side, qtyDec string) (string, error) {
	wantQty, err := strconv.ParseFloat(qtyDec, 64)
	if err != nil {
		return "", err
	}
	prefix := "slot-" + strings.ToLower(side) + "-"
	limit := 100
	var pageToken *string
	for {
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, lerr := c.Orders.ListOpen(kctx, nil, nil, pageToken, &limit, false, false, nil)
		cancel()
		if lerr != nil {
			return "", lerr
		}
		for _, o := range res.Orders {
			if !strings.EqualFold(o.Side, side) {
				continue
			}
			s := c.Catalogs.SymbolForSymbolID(o.SymbolID)
			if s == nil || *s != symbol {
				continue
			}
			if !strings.HasPrefix(o.ClientOrderID, prefix) {
				continue
			}
			oqStr, ferr := o.OrigQty.Format()
			if ferr != nil {
				continue
			}
			oq, perr := strconv.ParseFloat(oqStr, 64)
			if perr != nil {
				continue
			}
			if math.Abs(oq-wantQty) <= qtyEpsilon {
				return o.OrderID, nil
			}
		}
		if res.NextPageToken == "" {
			break
		}
		pageToken = &res.NextPageToken
	}
	return "", nil
}

// waitUntilTerminalOrTimeout memantau order lewat REST sampai status terminal (TerminalTsNs terisi)
// atau batas waktu maxWait habis. Mengembalikan (order, reachedTerminal, timedOut).
func waitUntilTerminalOrTimeout(ctx context.Context, c *polyester.Client, orderID string, maxWait time.Duration) (models.Order, bool, bool) {
	deadline := time.Now().Add(maxWait)
	timer := time.NewTimer(pollEvery)
	defer timer.Stop()
	// nextRest: kapan polling REST berikutnya boleh jalan. Zero = sekarang.
	// Saat REST backoff (403 / temporarily unavailable), loop tetap berputar
	// tiap pollEvery untuk cek stream, jadi konfirmasi fill tidak tertunda.
	var nextRest time.Time

	for {
		if ctx.Err() != nil {
			return models.Order{}, false, false
		}
		// Konfirmasi fill via stream (perbaikan 2026-12-10): saat badai
		// timeout, GetOrder gagal terus padahal order sudah terisi di bursa
		// — buy lalu dinyatakan gagal dan posisinya telantar tanpa jual
		// (SOL 4,12 telantar 30 menit, 2026-12-10). Stream sudah tahu
		// order terminal, jadi cek itu DULU sebelum polling REST.
		if st := streamTracker; st != nil {
			if o, ok := st.streamTerminal(orderID); ok {
				log.Printf("order %s: fill terkonfirmasi via stream (status %s, terisi %s)", orderID, o.Status, filledQty(o))
				return o, true, false
			}
		}

		wait := pollEvery
		if !time.Now().Before(nextRest) {
			o, err := getOrder(ctx, c, orderID)
			if err != nil {
				log.Printf("baca order %s: %v", orderID, err)
			} else if o.TerminalTsNs != "" {
				return o, true, false
			}
			if time.Now().After(deadline) {
				return models.Order{}, false, true
			}

			// Backoff panjang saat 403 (blokir Cloudflare): polling 1 detik
			// per slot menjaga blokir tetap hidup. Tunggu 30 detik, atau
			// sampai deadline bila sisa waktu lebih pendek dari itu.
			// (Perilaku 403 tidak diubah: tidur penuh 30 detik.)
			if isForbiddenErr(err) {
				if remaining := time.Until(deadline); remaining <= 30*time.Second {
					select {
					case <-time.After(remaining):
					case <-ctx.Done():
						return models.Order{}, false, false
					}
					return models.Order{}, false, true
				}
				wait = 30 * time.Second
				nextRest = time.Time{}
			} else {
				// Error "temporarily unavailable" (mis. order history,
				// 2026-12-20 21:43 UTC: 202 log dalam 90 detik dari
				// beberapa slot) backoff REST 15 detik; error lain dan
				// sukses non-terminal tetap pollEvery. Loop tetap cek
				// stream tiap pollEvery selama backoff REST.
				nextRest = time.Now().Add(restBackoffForErr(err))
			}
		}
		if time.Now().After(deadline) {
			return models.Order{}, false, true
		}
		// Bangun tepat saat REST berikutnya jatuh tempo bila itu lebih
		// cepat dari pollEvery; selain itu tick pollEvery untuk stream.
		if d := time.Until(nextRest); d > 0 && d < wait {
			wait = d
		}

		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(wait)

		select {
		case <-timer.C:
		case <-ctx.Done():
			return models.Order{}, false, false
		}
	}
}

// waitTerminal memeriksa order lewat REST sampai TerminalTsNs terisi atau batas waktu habis.
func waitTerminal(ctx context.Context, c *polyester.Client, orderID string, maxWait time.Duration) (models.Order, bool) {
	o, done, _ := waitUntilTerminalOrTimeout(ctx, c, orderID, maxWait)
	return o, done
}

// filledQty membaca CumQty sebagai string desimal.
func filledQty(o models.Order) string {
	f, err := o.CumQty.Format()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(f)
}

func isPositive(q string) bool {
	v, err := strconv.ParseFloat(q, 64)
	return err == nil && v > 0
}

// postOnceUntilFilled memasang order post-only, lalu mengulang sampai ada isi.
// floorPx hanya dipakai untuk sell: harga jual minimum (dari harga beli +
// profit minimum); order jual tidak pernah dipasang atau di-reprice di bawah floor.
// Mengembalikan (qty yang benar-benar terisi, harga order yang terisi, error).
// buyPxOverride: harga beli tetap untuk mode dislokasi (bid maker di bawah
// index). Kalau diisi dan side=="buy", order dipasang di harga itu dan TIDAK
// di-reprice (bid diskon menunggu di level itu sampai terisi/timeout).
// "" = perilaku normal (targetOrderPrice dari bid/ask).
// clampMakerPrice memastikan harga limit tetap MAKER terhadap book terbaru:
// buy harus di bawah best ask, sell harus di atas best bid (selisih minimal
// 1 tick). Mencegah post_only_cross saat harga acuan sudah basi — mis. harga
// dislokasi dihitung saat screening, lalu ask/bid bergerak melewatinya sebelum
// order dipasang. Mengembalikan harga yang sudah dijepit, atau harga asal bila
// tidak perlu dijepit / tidak bisa diparse.
func clampMakerPrice(side, px, bid, ask string) string {
	pxF, err1 := strconv.ParseFloat(px, 64)
	if err1 != nil || pxF <= 0 {
		return px
	}
	if side == "buy" {
		askF, err2 := strconv.ParseFloat(ask, 64)
		if err2 != nil || askF <= 0 || pxF < askF {
			return px
		}
		dec := priceDecimals(ask)
		tick := math.Pow(10, -float64(dec))
		np := askF - tick
		if np <= 0 {
			return px
		}
		return strconv.FormatFloat(np, 'f', dec, 64)
	}
	bidF, err2 := strconv.ParseFloat(bid, 64)
	if err2 != nil || bidF <= 0 || pxF > bidF {
		return px
	}
	dec := priceDecimals(bid)
	tick := math.Pow(10, -float64(dec))
	np := bidF + tick
	if np <= 0 {
		return px
	}
	return strconv.FormatFloat(np, 'f', dec, 64)
}

// isPostOnlyCrossErr mengenali penolakan post-only yang akan menyeberang
// book (post_only_cross): harga target basi/spread menyempit sebelum order
// sampai. Bukan error permanen: pasang ulang satu tick di sisi maker.
func isPostOnlyCrossErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "post_only_cross")
}

func isPostOnlyCrossReason(reason string) bool {
	return strings.Contains(strings.ToLower(reason), "post_only_cross")
}

// makerRetryPrice: harga pasang ulang sesudah post_only_cross, satu tick
// di sisi maker dari book terbaru (buy: bid - 1 tick, sell: ask + 1 tick).
// Tick tidak diketahui: diturunkan dari desimal bid/ask.
func makerRetryPrice(side, bid, ask, tickStr string) string {
	ref := bid
	if side == "sell" {
		ref = ask
	}
	refF, err := strconv.ParseFloat(strings.TrimSpace(ref), 64)
	if err != nil || refF <= 0 {
		return ""
	}
	tick, terr := strconv.ParseFloat(strings.TrimSpace(tickStr), 64)
	dec := priceDecimals(strings.TrimSpace(ref))
	if terr != nil || tick <= 0 {
		tick = math.Pow(10, -float64(dec))
	} else if d := priceDecimals(strings.TrimSpace(tickStr)); d > dec {
		dec = d
	}
	np := refF - tick
	if side == "sell" {
		np = refF + tick
	}
	if np <= 0 {
		return ""
	}
	return strconv.FormatFloat(np, 'f', dec, 64)
}

func postOnceUntilFilled(ctx context.Context, c *polyester.Client, symbol, side, qtyDec string, dryRun bool, floorPx string, buyPxOverride string, buyPx string) (string, string, error) {
	timeout := repriceTimeout(side)
	repriceIdx := 0
	crossRetries := 0
	crossRetryPx := ""

	for attempt := 1; attempt <= maxReprices; attempt++ {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		bid, ask, err := bestBidAsk(ctx, c, symbol)
		if err != nil {
			return "", "", err
		}
		// Stop-loss: best bid sudah jatuh > ambang di bawah harga beli ->
		// jangan pasang order baru, sinyalkan pemanggil untuk jual pasar.
		if side == "sell" && buyPx != "" && stopLossHit(buyPx, bid) {
			log.Printf("[%s] stop-loss: bid %s jatuh > %.0f bps di bawah beli %s, jual pasar", symbol, bid, sellStoplossBps(), buyPx)
			return "", "", errStopLoss
		}
		var px string
		if crossRetryPx != "" {
			px = crossRetryPx
			crossRetryPx = ""
		} else if side == "sell" {
			px = targetSellPrice(bid, ask, floorPx)
		} else if buyPxOverride != "" {
			px = buyPxOverride
		} else {
			px = targetOrderPrice(side, bid, ask)
		}
		// Jepit harga ke book terbaru supaya tetap maker (anti post_only_cross).
		// Harga dislokasi dihitung saat screening (bisa basi); kalau ask/bid
		// sudah bergerak melewatinya, order akan ditolak exchange.
		if clamped := clampMakerPrice(side, px, bid, ask); clamped != px {
			log.Printf("[%s] harga %s dijepit jadi maker: %s -> %s (bid %s / ask %s)", symbol, side, px, clamped, bid, ask)
			px = clamped
		}

		oid, err := placePostOnly(ctx, c, symbol, side, qtyDec, px, dryRun)
		if err != nil {
			if dryRun {
				return "", "", err
			}
			// Hasil pasang AMBIGU (mis. deadline_exceeded): order mungkin
			// sudah diterima exchange walau responsnya hilang. Jangan
			// langsung pasang duplikat — cek dulu apakah order kita
			// ternyata terbuka; kalau ya, pantau order itu. Kalau tidak
			// ada, kembalikan error supaya pemanggil retry normal.
			recovered, rerr := findPlacedOrder(ctx, c, symbol, side, qtyDec)
			if rerr != nil {
				log.Printf("[%s] pasang %s gagal (%v); cek open order gagal: %v", symbol, side, err, rerr)
				return "", "", err
			}
			if recovered == "" {
				// post_only_cross sinkron: jangan gagalkan slot, pasang
				// ulang satu tick di sisi maker dari book terbaru.
				if isPostOnlyCrossErr(err) && crossRetries < 3 && ctx.Err() == nil {
					if nb, na, berr := bestBidAsk(ctx, c, symbol); berr == nil {
						if rp := makerRetryPrice(side, nb, na, tickSizeFor(c, symbol)); rp != "" {
							crossRetries++
							crossRetryPx = rp
							log.Printf("[%s] %s post_only_cross, pasang ulang di %s (bid %s / ask %s, retry %d/3)", symbol, side, rp, nb, na, crossRetries)
							continue
						}
					}
				}
				return "", "", err
			}
			log.Printf("[%s] pasang %s gagal (%v) tapi order ternyata terbuka (oid=%s), dipantau", symbol, side, err, recovered)
			oid = recovered
		}
		if dryRun {
			return qtyDec, px, nil
		}

		var o models.Order
		for {
			var done, timedOut bool
			o, done, timedOut = waitUntilTerminalOrTimeout(ctx, c, oid, timeout)
			if done || !timedOut {
				if ctx.Err() != nil {
					// Context habis (mis. orderTimeout beli 10 mnt):
					// order masih terbuka di bursa — batalkan supaya
					// tidak jadi yatim. Tanpa ini, order yang
					// ditinggal tetap live dan bisa terisi tanpa slot
					// yang memantau (terjadi 2026-12-04 17:21 WIB:
					// buy ARB-USDT @0.116 oid P2W95Yo49wk ditinggal
					// setelah "beli gagal: context deadline exceeded",
					// tetap terbuka 25+ mnt sampai dibatalkan manual).
					bg := context.WithoutCancel(ctx)
					if cerr := cancelOrder(bg, c, symbol, oid); cerr != nil {
						log.Printf("[%s] batal (context habis): %v", symbol, cerr)
					}
					o, _ = waitTerminal(bg, c, oid, terminalWait)
					// Isi parsial JANGAN dibuang: pemanggil (buy:
					// lanjut jual; sell: catat terjual) sudah
					// menangani (qty, err) bersamaan.
					if q := filledQty(o); isPositive(q) {
						log.Printf("[%s] %s terisi %s @%s (status %s) sebelum context habis", symbol, side, q, px, o.Status)
						return q, px, ctx.Err()
					}
					return "", "", ctx.Err()
				}
				break
			}

			// Cek apakah harga target baru berubah cukup signifikan dari harga order aktif.
			nextBid, nextAsk, berr := bestBidAsk(ctx, c, symbol)
			if berr != nil {
				log.Printf("[%s] %s cek harga saat timeout gagal: %v, pertahankan antrean", symbol, side, berr)
				continue
			}
			// Stop-loss saat reprice: bid jatuh > ambang -> batalkan order
			// aktif, lalu sinyalkan pemanggil untuk jual pasar.
			if side == "sell" && buyPx != "" && stopLossHit(buyPx, nextBid) {
				log.Printf("[%s] stop-loss: bid %s jatuh > %.0f bps di bawah beli %s, batalkan & jual pasar", symbol, nextBid, sellStoplossBps(), buyPx)
				bg := context.WithoutCancel(ctx)
				if cerr := cancelOrder(bg, c, symbol, oid); cerr != nil {
					log.Printf("[%s] batal (stop-loss): %v", symbol, cerr)
				}
				o, _ = waitTerminal(bg, c, oid, terminalWait)
				// Isi parsial order yang dibatalkan JANGAN dibuang: kalau
				// dikembalikan sebagai "" pemanggil mengira belum ada yang
				// terjual dan jual pasar memakai qty penuh -> Insufficient
				// funds (terjadi di ARB 2026-12-03: terisi 845,4 lalu jual
				// pasar 2361,4 gagal, sisa yatim 1516,2 nyangkut).
				if q := filledQty(o); isPositive(q) {
					log.Printf("[%s] %s terisi %s @%s (status %s) sebelum stop-loss", symbol, side, q, px, o.Status)
					return q, px, errStopLoss
				}
				return "", "", errStopLoss
			}
			var nextPx string
			if side == "sell" {
				nextPx = targetSellPrice(nextBid, nextAsk, floorPx)
			} else if buyPxOverride != "" {
				nextPx = buyPxOverride
			} else {
				nextPx = targetOrderPrice(side, nextBid, nextAsk)
			}
			if !shouldReprice(px, nextPx) {
				log.Printf("[%s] %s belum terisi %v, target %s -> %s (< %.1f bps) -> pertahankan antrean",
					symbol, side, timeout, px, nextPx, minRepriceDeltaBps)
				continue
			}

			repriceIdx++
			log.Printf("[%s] %s belum terisi %v (reprice %d), harga %s -> %s, batalkan dan pasang ulang",
				symbol, side, timeout, repriceIdx, px, nextPx)

			bg := context.WithoutCancel(ctx)
			if err := cancelOrder(bg, c, symbol, oid); err != nil {
				log.Printf("[%s] batal: %v (mungkin sudah terisi, cek status)", symbol, err)
			}
			o, done = waitTerminal(bg, c, oid, terminalWait)
			if !done {
				return "", "", fmt.Errorf("status akhir %s belum terminal setelah batal. Cek aplikasi secara manual", oid)
			}
			break
		}

		if strings.Contains(strings.ToLower(o.Status), "reject") {
			// post_only_cross asinkron (BONK 2026-12-20 21:23 UTC):
			// pasang ulang satu tick di sisi maker, maks 3x, bukan
			// langsung menggagalkan slot.
			if isPostOnlyCrossReason(o.RejectReason) && crossRetries < 3 && ctx.Err() == nil {
				if nb, na, berr := bestBidAsk(ctx, c, symbol); berr == nil {
					if rp := makerRetryPrice(side, nb, na, tickSizeFor(c, symbol)); rp != "" {
						// Jual tidak boleh di bawah floor profit.
						if side == "sell" && floorPx != "" {
							if rpF, e1 := strconv.ParseFloat(rp, 64); e1 == nil {
								if flF, e2 := strconv.ParseFloat(floorPx, 64); e2 == nil && rpF < flF {
									return "", "", fmt.Errorf("order %s ditolak: %s (retry %s di bawah floor %s)", oid, o.RejectReason, rp, floorPx)
								}
							}
						}
						crossRetries++
						crossRetryPx = rp
						log.Printf("[%s] %s ditolak post_only_cross, pasang ulang di %s (bid %s / ask %s, retry %d/3)", symbol, side, rp, nb, na, crossRetries)
						continue
					}
				}
			}
			return "", "", fmt.Errorf("order %s ditolak: %s", oid, o.RejectReason)
		}
		if q := filledQty(o); isPositive(q) {
			log.Printf("[%s] %s terisi %s @%s (status %s)", symbol, side, q, px, o.Status)
			return q, px, nil
		}
		log.Printf("[%s] %s tanpa isi (status %s), pasang ulang di harga terbaru", symbol, side, o.Status)
	}
	return "", "", fmt.Errorf("%s %s belum terisi setelah %d percobaan", side, symbol, maxReprices)
}

// buyPostOnly: beli di harga target beli. Jika ditolak karena desimal/step size qty,
// turunkan presisi desimal pair secara bertahap dan coba ulang.
// Mengembalikan (qty terisi, harga order yang terisi, error).
func buyPostOnly(ctx context.Context, c *polyester.Client, symbol, qtyDec string, dryRun bool, buyPxOverride string) (string, string, error) {
	rawQty, err := strconv.ParseFloat(qtyDec, 64)
	if err != nil || rawQty <= 0 {
		return "", "", fmt.Errorf("qty beli tidak valid %q", qtyDec)
	}

	curQty := qtyDec
	for {
		filled, fillPx, err := postOnceUntilFilled(ctx, c, symbol, "buy", curQty, dryRun, "", buyPxOverride, "")
		if err == nil || !isQtyPrecisionErr(err) {
			return filled, fillPx, err
		}

		curDec := getQtyDecimals(symbol)
		nextDec, ok := lowerQtyDecimals(symbol, curDec)
		if !ok {
			return "", "", err
		}

		nextQty := formatQtyWithDec(rawQty, nextDec)
		nextVal, perr := strconv.ParseFloat(nextQty, 64)
		if perr != nil || nextVal <= 0 || nextQty == curQty {
			return "", "", err
		}
		log.Printf("[%s] sesuaikan desimal qty %d -> %d (%s -> %s) karena: %v",
			symbol, curDec, nextDec, curQty, nextQty, err)
		curQty = nextQty
	}
}

// isInsufficientFundsErr mengenali error saldo tidak cukup dari bursa.
// Terjadi saat jual: qty nominal hasil beli sedikit lebih besar dari saldo
// base yang benar-benar diterima, karena fee maker dipotong dari base.
// Mengurangi qty sedikit lalu coba ulang lebih baik daripada mencatat yatim.
func isInsufficientFundsErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "insufficient funds")
}

// isBelowMinimumErr mengenali error validasi permanen bursa: qty atau
// notional di bawah minimum pair ("quantity is below the pair minimum" /
// "order notional is below the pair minimum"). Tidak akan pernah berhasil
// diulang — sisa posisi adalah debu. Terjadi 2026-12-04 pagi di DOGE-USDT
// (sisa 1,365188) dan AVAX-USDT (sisa 0,550947): sellWithRetry mengulang
// sampai deadline 20 menit (100+ percobaan gagal tiap sisa debu) karena
// error ini diperlakukan sebagai sementara.
func isBelowMinimumErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "below the pair minimum")
}

// isStepSizeErr mengenali error validasi permanen bursa: qty tidak kelipatan
// step size pair ("quantity does not align with the pair step size").
// Mengulang qty yang sama tidak akan pernah berhasil — qty harus dibulatkan
// ke bawah ke kelipatan step dulu. Terjadi 2026-12-06 malam di ARB-USDT
// (saldo yatim 85,723780, step 0,1): sellWithRetry mengulang 90+ percobaan
// sampai deadline 20 menit karena error ini diperlakukan sebagai sementara.
func isStepSizeErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "does not align with the pair step size")
}

// isCancelOnlyErr mengenali pair yang sedang cancel-only di bursa
// ("Pair is in cancel-only mode; only cancellations are allowed").
// Order baru apa pun ditolak selama mode ini, jadi mengulang tiap
// beberapa detik sampai deadline hanya membanjiri API/log. Terjadi
// 2026-12-17 pagi di USDC-USDT: reward klaim USDC 125 direlist yatim,
// pair-nya cancel-only, sellWithRetry mengulang 100+ kali dalam
// 15 menit. Menyerah segera; relist yatim mencoba lagi tiap 60 detik
// dan otomatis berhasil begitu pair dibuka lagi.
func isCancelOnlyErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "cancel-only")
}

// isForbiddenErr mengenali blokir 403 (Cloudflare/WAF di depan API).
// 2026-12-20 10:04 UTC semua endpoint mulai 403 "Sorry, you have been
// blocked"; polling order tiap 1 detik x beberapa slot + retry jual
// tiap 5 detik menghasilkan 250+ request/menit yang justru menjaga
// blokir tetap hidup. Saat 403, pemanggil wajib backoff panjang
// (30-60 detik) supaya blokir sempat lepas.
func isForbiddenErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "403 forbidden") || strings.Contains(msg, "permission_denied")
}

// isTemporarilyUnavailableErr mengenali error bursa yang sedang tidak
// tersedia sementara, mis. "Order history is temporarily unavailable;
// retry the request." (2026-12-20 21:43 UTC) dan "The service is
// starting or temporarily unavailable. Retry later." Polling REST tiap
// 1 detik per slot hanya membanjiri log/API (202 baris dalam 90 detik);
// pemanggil wajib backoff REST, tapi cek stream tetap tiap detik.
func isTemporarilyUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "temporarily unavailable")
}

// restBackoffForErr: jeda sebelum polling REST berikutnya sesudah error
// baca order. 403 = 30 detik (perilaku lama, tidak diubah),
// temporarily unavailable = 15 detik, error lain / tanpa error =
// pollEvery (1 detik) seperti sebelumnya.
func restBackoffForErr(err error) time.Duration {
	switch {
	case isForbiddenErr(err):
		return 30 * time.Second
	case isTemporarilyUnavailableErr(err):
		return 15 * time.Second
	default:
		return pollEvery
	}
}

// catalogForbiddenBackoff: jeda retry katalog saat 403 naik bertahap
// 60 -> 120 -> 240 -> 300 detik (cap). Retry tetap 1x/menit selama
// 10+ menit pada 2026-12-20 17:19-17:29 WIB tidak melepas blokir
// Cloudflare; turun ke 1x/5 menit memberi blokir kesempatan kedaluwarsa
// sambil tetap pulih otomatis <=5 menit sesudah blokir lepas.
func catalogForbiddenBackoff(attempt int) time.Duration {
	switch {
	case attempt <= 1:
		return 60 * time.Second
	case attempt == 2:
		return 120 * time.Second
	case attempt == 3:
		return 240 * time.Second
	default:
		return 300 * time.Second
	}
}

// floorToStepSize membulatkan qty ke bawah ke kelipatan step (fungsi murni,
// bisa dites tanpa katalog).
func floorToStepSize(qty, step float64) float64 {
	if step <= 0 || qty <= 0 {
		return 0
	}
	// Epsilon kecil melawan galat float (mis. 85,7/0,1 = 856,9999999).
	return math.Floor(qty/step+1e-9) * step
}

// floorToStep membulatkan qty ke bawah ke kelipatan step pair dari katalog.
// Mengembalikan qty yang dibulatkan dan true kalau step diketahui; false
// kalau katalog tidak punya constraints untuk simbol itu (pemanggil putuskan
// sendiri: teruskan qty asli atau menyerah).
func floorToStep(client *polyester.Client, symbol string, qty float64) (float64, bool) {
	if client == nil || client.Catalogs == nil {
		return qty, false
	}
	pc, ok := client.Catalogs.PairConstraintsForSymbol(symbol)
	if !ok {
		return qty, false
	}
	step, err := strconv.ParseFloat(strings.TrimSpace(pc.StepSize), 64)
	if err != nil || step <= 0 {
		return qty, false
	}
	return floorToStepSize(qty, step), true
}

// tickSizeFor mengambil tick_size pair dari katalog untuk pembulatan floor
// jual (floorPriceBpsTick). "" kalau katalog tidak tahu: pemanggil jatuh
// ke pembulatan desimal lama.
func tickSizeFor(client *polyester.Client, symbol string) string {
	if client == nil || client.Catalogs == nil {
		return ""
	}
	pc, ok := client.Catalogs.PairConstraintsForSymbol(symbol)
	if !ok {
		return ""
	}
	return strings.TrimSpace(pc.TickSize)
}

// sellMarket menjual qtyDec segera di harga pasar (limit di best bid,
// postOnly=false supaya langsung terisi sebagai taker). Dipakai kalau posisi
// sudah terlalu lama tidak terjual di floor — bebaskan modal walau untung
// tipis / breakeven / rugi kecil, daripada modal diam. Mengembalikan qty terjual.
// cancelOpenSells membatalkan semua order jual terbuka untuk simbol.
// Dipakai sebelum jual pasar (stop-loss / timeout / sweep): dana bisa
// terkunci di order limit lama yang belum dibatalkan — tanpa batal dulu,
// jual pasar gagal "Insufficient funds" dan posisi jadi yatim.
// Terjadi 2026-12-04 07:57 WIB di ETH-USDT: stop-loss terpicu dari cek
// awal postOnceUntilFilled (jalur itu tidak membatalkan order, tidak
// seperti jalur stop-loss saat reprice), lalu jual pasar 0.088595 ETH
// gagal karena limit sell-nya masih terbuka. Best-effort: gagal baca /
// gagal batal hanya dicatat, jual pasar tetap dicoba (logika retry
// pemanggil mengoreksi qty dari saldo asli bila masih kurang).
func cancelOpenSells(ctx context.Context, c *polyester.Client, symbol string) {
	limit := 100
	var pageToken *string
	for {
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, lerr := c.Orders.ListOpen(kctx, nil, nil, pageToken, &limit, false, false, nil)
		cancel()
		if lerr != nil {
			log.Printf("[%s] batal sell terbuka: baca open order gagal: %v", symbol, lerr)
			return
		}
		for _, o := range res.Orders {
			if !strings.EqualFold(o.Side, "sell") {
				continue
			}
			s := c.Catalogs.SymbolForSymbolID(o.SymbolID)
			if s == nil || *s != symbol {
				continue
			}
			if cerr := cancelOrder(ctx, c, symbol, o.OrderID); cerr != nil {
				log.Printf("[%s] batal sell terbuka %s gagal: %v", symbol, o.OrderID, cerr)
				continue
			}
			log.Printf("[%s] batal sell terbuka %s sebelum jual pasar", symbol, o.OrderID)
		}
		if res.NextPageToken == "" {
			break
		}
		pageToken = &res.NextPageToken
	}
}

func sellMarket(ctx context.Context, c *polyester.Client, symbol, qtyDec string, dryRun bool) (string, error) {
	want, err := strconv.ParseFloat(qtyDec, 64)
	if err != nil || want <= 0 {
		return formatQtyWithDec(0, getQtyDecimals(symbol)), fmt.Errorf("qty jual market tidak valid %q", qtyDec)
	}
	if dryRun {
		return qtyDec, nil
	}
	// Batalkan dulu sell limit yang masih terbuka untuk simbol ini supaya
	// dana tidak terkunci (Insufficient funds) saat jual pasar.
	cancelOpenSells(ctx, c, symbol)
	bid, _, err := bestBidAsk(ctx, c, symbol)
	if err != nil {
		return formatQtyWithDec(0, getQtyDecimals(symbol)), err
	}
	dec := getQtyDecimals(symbol)
	qtyStr := formatQtyWithDec(want, dec)
	seq := clientOrderSeq.Add(1)
	_ = seq
	// client_order_id maks 36 karakter. Prefix lama "slot-sell-market-"
	// + unixnano + seq = 38 karakter -> SELALU ditolak exchange
	// ("client_order_id must be 1 to 36 characters"), sehingga jual pasar
	// timeout/stop-loss/sweep tidak pernah jalan dan posisi jadi yatim.
	// Prefix pendek "slm-" + unixnano = 23 karakter, unik & muat.
	cid := fmt.Sprintf("slm-%d", time.Now().UnixNano())
	sym := symbol
	tif := "gtc"
	price := models.PriceFromDecimal(bid)
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := c.Orders.Create(kctx, models.CreateOrderRequest{
		Symbol:        &sym,
		Side:          "sell",
		OrderType:     "limit",
		TIF:           &tif,
		Qty:           models.QtyFromDecimal(qtyStr),
		Price:         &price,
		PostOnly:      false,
		ClientOrderID: &cid,
	}, nil)
	if err != nil {
		return formatQtyWithDec(0, dec), fmt.Errorf("pasang jual market %s: %w", symbol, err)
	}
	log.Printf("order sell MARKET terkirim: %s qty=%s harga=%s oid=%s", symbol, qtyStr, bid, res.OrderID)
	// Tunggu sampai terminal (marketable limit biasanya langsung terisi).
	bg := context.WithoutCancel(ctx)
	o, done := waitTerminal(bg, c, res.OrderID, terminalWait)
	if !done {
		return formatQtyWithDec(0, dec), fmt.Errorf("jual market %s belum terminal, cek manual (oid %s)", symbol, res.OrderID)
	}
	if q := filledQty(o); isPositive(q) {
		log.Printf("[%s] sell market terisi %s @%s (status %s)", symbol, q, bid, o.Status)
		return q, nil
	}
	return formatQtyWithDec(0, dec), fmt.Errorf("jual market %s tanpa isi (status %s)", symbol, o.Status)
}

// sellTimeoutMin: batas waktu posisi menunggu terjual di floor sebelum
// dilepas di harga pasar. Env SELL_TIMEOUT_MIN, default "30" menit.
// 0 = tidak ada timeout (perilaku lama: tunggu floor sampai terjual).
func sellTimeoutMin() float64 {
	v := envF("SELL_TIMEOUT_MIN", "20")
	if v < 0 {
		return 0
	}
	return v
}

// sellProfitMin: durasi tahap 1 jual bertahap (floor profit). Env
// SELL_PROFIT_MIN, default "10" menit. Setelah ini floor turun ke break-even.
func sellProfitMin() float64 {
	v := envF("SELL_PROFIT_MIN", "10")
	if v < 0 {
		return 0
	}
	return v
}

// sellBreakevenBps: floor tahap 2 jual bertahap (titik impas). Env
// SELL_BREAKEVEN_BPS, default "8" (= fee maker 4 bps x 2 fill di VIP 4).
func sellBreakevenBps() float64 {
	v := envF("SELL_BREAKEVEN_BPS", "8")
	if v < 0 {
		return 0
	}
	return v
}

// sellStoplossBps: ambang stop-loss. Env SELL_STOPLOSS_BPS, default "50".
// Kalau best bid jatuh lebih dari ini di bawah harga beli, jual pasar
// langsung (jangan tunggu timeout).
func sellStoplossBps() float64 {
	v := envF("SELL_STOPLOSS_BPS", "50")
	if v < 0 {
		return 0
	}
	return v
}

// errStopLoss: sinyal stop-loss dari postOnceUntilFilled — harga jatuh di
// bawah ambang. Pemanggil (sellWithRetry) harus jual pasar langsung.
var errStopLoss = errors.New("stop-loss: harga jatuh di bawah ambang")

// errOCOTimeout: OCO dibatalkan karena deadline lewat sebelum satu leg
// terisi. Pemanggil (sellWithRetry) harus jual sisa di pasar langsung.
var errOCOTimeout = errors.New("oco timeout: deadline lewat sebelum satu leg terisi")

// stopLossHit: true kalau best bid sudah lebih dari sellStoplossBps()
// di bawah harga beli. buyPx/bid kosong atau tidak valid -> false (aman).
func stopLossHit(buyPx, bid string) bool {
	if sellStoplossBps() <= 0 {
		return false
	}
	buy, err1 := strconv.ParseFloat(strings.TrimSpace(buyPx), 64)
	b, err2 := strconv.ParseFloat(strings.TrimSpace(bid), 64)
	if err1 != nil || err2 != nil || buy <= 0 || b <= 0 {
		return false
	}
	return b < buy*(1.0-sellStoplossBps()/10000.0)
}

// (harga beli + profit minimum). Sisa yang belum terjual diulang sampai habis.
// Kalau pasang jual gagal "Insufficient funds" (saldo base sedikit kurang
// karena fee), qty dikurangi 0.5% lalu dicoba lagi (maks 5x) sebelum menyerah.
// Mengembalikan jumlah yang sudah terjual (bisa > 0 walau err != nil), agar pemanggil
// tahu sisa yang sebenarnya dan tidak menjual ulang bagian yang sudah laku.
// sellPostOnly: jual qtyDec di harga target jual, tidak pernah di bawah floorPx
// (harga beli + profit minimum). Sisa yang belum terjual diulang sampai habis.
func sellPostOnly(ctx context.Context, c *polyester.Client, symbol, qtyDec string, dryRun bool, floorPx string, buyPx string) (string, error) {
	want, err := strconv.ParseFloat(qtyDec, 64)
	if err != nil || want <= 0 {
		return formatQtyWithDec(0, getQtyDecimals(symbol)), fmt.Errorf("qty jual tidak valid %q", qtyDec)
	}
	if dryRun {
		return qtyDec, nil
	}

	dec := getQtyDecimals(symbol)
	minStep := math.Pow(10, -float64(dec))
	remaining := want
	sold := 0.0
	shrinks := 0
	for remaining >= qtyEpsilon {
		if ctx.Err() != nil {
			return formatQtyWithDec(sold, dec), ctx.Err()
		}
		stepStr := formatQtyWithDec(remaining, dec)
		step, err := strconv.ParseFloat(stepStr, 64)
		if err != nil || step < minStep {
			break
		}
		got, _, err := postOnceUntilFilled(ctx, c, symbol, "sell", stepStr, false, floorPx, "", buyPx)
		// Isi parsial bisa ikut error (mis. stop-loss membatalkan order
		// yang sudah terisi sebagian): catat dulu supaya tidak hilang
		// dan tidak dijual ulang oleh pemanggil.
		filled, ferr := strconv.ParseFloat(got, 64)
		if ferr == nil && filled > 0 {
			sold += filled
			remaining -= filled
		}
		if err != nil {
			// Saldo base kurang: JANGAN kecilkan buta 0.5% lalu ulang 5x.
			// Baca dulu saldo ASLI dari exchange (perbaikan 2026-12-08,
			// temuan audit: posisi hantu — koin sudah terjual tapi ledger
			// internal masih mencatat sisa, sehingga 5x retry selalu gagal
			// "Insufficient funds" dan membanjiri API/log):
			// - saldo 0: langsung serahkan error ke pemanggil tanpa retry;
			//   pemanggil (sellWithRetry) mencatat yatim.
			// - saldo < sisa: koreksi sisa ke saldo asli, coba lagi.
			// - saldo cukup / baca saldo gagal: baru kecilkan 0.5% (maks 5x)
			//   seperti dulu (balapan dengan order lain).
			if isInsufficientFundsErr(err) {
				actual, berr := baseBalanceStable(ctx, c, symbol, remaining)
				if berr == nil {
					if actual < qtyEpsilon {
						return formatQtyWithDec(sold, dec), err
					}
					if actual < remaining {
						log.Printf("[%s] jual: saldo asli %.6f < sisa %.6f, koreksi qty jual", symbol, actual, remaining)
						remaining = actual
						shrinks = 0
						continue
					}
				}
				if shrinks < 5 {
					shrinks++
					remaining = remaining * 0.995
					log.Printf("[%s] jual kurang saldo, kecilkan qty jadi %s (percobaan %d/5): %v",
						symbol, formatQtyWithDec(remaining, dec), shrinks, err)
					continue
				}
			}
			return formatQtyWithDec(sold, dec), err
		}
		shrinks = 0
		if ferr != nil || filled <= 0 {
			return formatQtyWithDec(sold, dec), fmt.Errorf("jumlah terjual tidak valid %q", got)
		}
	}
	return formatQtyWithDec(sold, dec), nil
}

// triggerStatus membaca status satu leg OCO (trigger) dari bursa.
// Mengembalikan status ("created"/"armed"/"running"/"completed"/"canceled"/
// "failed"/"paused") atau "" bila gagal dibaca (API timeout) — pemanggil
// boleh coba lagi, jangan batalkan OCO hanya karena sekali gagal baca.
func triggerStatus(ctx context.Context, c *polyester.Client, triggerID string) string {
	if triggerID == "" {
		return ""
	}
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tr, err := c.Triggers.Get(kctx, nil, triggerID, nil)
	if err != nil || tr == nil {
		return ""
	}
	return tr.Status
}

// cancelOCO membatalkan satu OCO lewat OrderListID-nya: kedua leg berakhir
// batal dan qty yang ditahan dilepas. Gagal batal (mis. OCO sudah berakhir
// karena satu leg terisi tepat saat dibatalkan) bukan error fatal — dicatat
// saja, pemanggil lanjut membaca saldo asli.
func cancelOCO(ctx context.Context, c *polyester.Client, orderListID, symbol string) {
	if orderListID == "" {
		return
	}
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := c.Triggers.CancelOco(kctx, nil, orderListID, nil)
	if err != nil {
		log.Printf("[%s] OCO batal list %s: %v (mungkin satu leg sudah terisi)", symbol, orderListID, err)
		return
	}
	log.Printf("[%s] OCO dibatalkan: list %s", symbol, orderListID)
}

// sellOCO menjual qtyDec via satu OCO (sell): TakeProfit di floorPx (limit
// GTC) + StopLoss di buyPx-SELL_STOPLOSS_BPS (market IOC). Satu leg terisi,
// leg satunya batal otomatis oleh bursa — bot tidak perlu memantau harga
// dan membatalkan sendiri seperti jalur jual lama. Mengembalikan sisa yang
// belum terjual (0 bila sudah habis). Kalau deadline lewat sebelum satu leg
// terisi, OCO dibatalkan dan dikembalikan errOCOTimeout supaya pemanggil
// jual sisa di pasar. Kalau OCO gagal dibuat (mis. saldo kurang), qty
// dikoreksi ke saldo asli lalu dicoba lagi (maks 3x), seperti jalur lama.
// Catatan: floor bertahap TIDAK berlaku di jalur OCO — TP dipatok di floor
// awal (buyPx + profitFloorBps) saat OCO dibuat, tidak turun ke break-even
// seiring waktu. Itu harga yang dibayar untuk eksekusi otomatis di bursa.
func sellOCO(ctx context.Context, c *polyester.Client, symbol, qtyDec string, dryRun bool, floorPx, buyPx string, deadline time.Time) (float64, error) {
	want, err := strconv.ParseFloat(strings.TrimSpace(qtyDec), 64)
	if err != nil || want <= 0 {
		return want, fmt.Errorf("qty jual OCO tidak valid %q", qtyDec)
	}
	if dryRun {
		log.Printf("[%s] DRY-RUN OCO sell: qty=%s TP=%s SL=buy-%.0fbps", symbol, qtyDec, floorPx, sellStoplossBps())
		return 0, nil
	}
	buy, err := strconv.ParseFloat(strings.TrimSpace(buyPx), 64)
	if err != nil || buy <= 0 {
		return want, fmt.Errorf("harga beli OCO tidak valid %q", buyPx)
	}
	sl := buy * (1.0 - sellStoplossBps()/10000.0)
	dec := priceDecimals(floorPx)
	slPx := strconv.FormatFloat(sl, 'f', dec, 64)
	tpPx := floorPx
	tp, _ := strconv.ParseFloat(strings.TrimSpace(tpPx), 64)
	if tp <= sl {
		return want, fmt.Errorf("OCO TP %s tidak di atas SL %s", tpPx, slPx)
	}

	// Cek harga dulu (perbaikan 2026-12-09): kalau harga sudah melewati TP
	// atau SL, bursa menolak OCO ("trigger_would_trigger_immediately") —
	// 8 OCO gagal di 5 menit pertama 2026-12-09 karena harga bergerak
	// >12bps (TP) antara beli terisi dan OCO dibuat, dan karena OCO itu
	// atomik, kedua leg gagal sekaligus. Kalau sudah lewat, jual pasar
	// langsung saja (untung/rugi sudah di depan mata) daripada buang waktu
	// buat OCO yang pasti gagal. Kalau baca harga gagal, lanjut buat OCO
	// seperti biasa (fallback jalur lama yang menangani).
	if bid, _, berr := bestBidAsk(ctx, c, symbol); berr == nil {
		if bidF, perr := strconv.ParseFloat(strings.TrimSpace(bid), 64); perr == nil && bidF > 0 {
			if bidF >= tp || bidF <= sl {
				leg, legPx := "TP", tpPx
				if bidF <= sl {
					leg, legPx = "SL", slPx
				}
				log.Printf("[%s] OCO dilewati: bid %s sudah lewat %s %s, jual pasar langsung", symbol, bid, leg, legPx)
				soldStr, merr := sellMarket(ctx, c, symbol, formatQtyWithDec(want, getQtyDecimals(symbol)), dryRun)
				sold, _ := strconv.ParseFloat(soldStr, 64)
				if merr != nil {
					return want, merr
				}
				return want - sold, nil
			}
		}
	}

	// Buat OCO. ClientListID unik per percobaan supaya retry yang hasilnya
	// tidak diketahui mengembalikan OCO yang sama, bukan OCO ganda.
	seq := clientOrderSeq.Add(1)
	clid := fmt.Sprintf("slot-oco-%d-%d", time.Now().UnixNano(), seq)
	qty := want
	var res models.CreateOcoResult
	created := false
	for attempt := 0; attempt < 3; attempt++ {
		qtyStr := formatQtyWithDec(qty, getQtyDecimals(symbol))
		tpLimit := models.PriceFromDecimal(tpPx)
		in := models.CreateOcoInput{
			Symbol: symbol,
			Side:   "sell",
			Qty:    models.QtyFromDecimal(qtyStr),
			TakeProfit: models.RiskLegInput{
				TriggerPrice: models.PriceFromDecimal(tpPx),
				LimitPrice:   &tpLimit,
			},
			StopLoss: models.RiskLegInput{
				TriggerPrice: models.PriceFromDecimal(slPx),
			},
			ClientListID: &clid,
		}
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err = c.Triggers.CreateOco(kctx, nil, in, nil)
		cancel()
		if err == nil {
			created = true
			break
		}
		if !isInsufficientFundsErr(err) {
			return want, fmt.Errorf("buat OCO %s: %w", symbol, err)
		}
		// Saldo kurang: baca saldo asli, koreksi qty (perbaikan 2026-12-08).
		actual, berr := baseBalance(ctx, c, symbol)
		if berr != nil {
			return want, fmt.Errorf("buat OCO %s: %w", symbol, err)
		}
		if actual < qtyEpsilon {
			return want, err // saldo 0: posisi hantu, serahkan error (yatim)
		}
		if actual < qty {
			log.Printf("[%s] OCO: saldo asli %.6f < qty %.6f, koreksi qty", symbol, actual, qty)
			qty = actual
			continue
		}
		return want, fmt.Errorf("buat OCO %s: %w", symbol, err)
	}
	if !created {
		return want, fmt.Errorf("buat OCO %s: %w", symbol, err)
	}
	log.Printf("[%s] OCO sell terkirim: qty=%.6f TP=%s SL=%s list=%s", symbol, qty, tpPx, slPx, res.OrderListID)

	// Tunggu satu leg terisi. Poll status kedua leg tiap 5 detik.
	// "completed" di satu leg = leg itu terisi (leg satunya batal otomatis).
	// "canceled" di satu leg saja BUKAN error — itu efek leg satunya terisi.
	// Baru error bila KEDUA leg "canceled" tanpa satu pun "completed",
	// atau satu leg "failed".
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			cancelOCO(ctx, c, res.OrderListID, symbol)
			return qty, ctx.Err()
		case <-ticker.C:
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			cancelOCO(ctx, c, res.OrderListID, symbol)
			return qty, errOCOTimeout
		}
		tpStatus := triggerStatus(ctx, c, res.TakeProfitTriggerID)
		slStatus := triggerStatus(ctx, c, res.StopLossTriggerID)
		if tpStatus == "" && slStatus == "" {
			// Kedua leg gagal dibaca (API timeout): jangan batalkan,
			// coba lagi di poll berikutnya.
			log.Printf("[%s] OCO: gagal baca status kedua leg, coba lagi", symbol)
			continue
		}
		if tpStatus == "completed" || slStatus == "completed" {
			leg := "TP"
			if slStatus == "completed" {
				leg = "SL"
			}
			// Hitung yang terjual dari saldo asli (lebih bisa dipercaya
			// daripada menebak dari status leg).
			actual, berr := baseBalance(ctx, c, symbol)
			sold := qty
			if berr == nil {
				sold = qty - actual
				if sold < 0 {
					sold = 0
				}
				if sold > qty {
					sold = qty
				}
			}
			if sold < qtyEpsilon {
				// Leg dilaporkan "completed" tapi saldo tidak berkurang:
				// status salah baca saat API lambat, ATAU trigger TP baru
				// fire tapi order limit-nya belum terisi (terjadi 8x
				// 2026-12-09 22:00-22:32 saat api.testnet.polyester.com
				// timeout berulang; trigger masih "running" di
				// ListTriggers). Jangan akhiri siklus seolah terjual —
				// lanjut polling; deadline tetap melindungi (batal +
				// jual pasar). Tanpa ini slot bebas prematur, posisi
				// ganda menumpuk (ETH 2 OCO jalan bersamaan) dan sisa
				// posisi kehilangan pengelola slotnya.
				log.Printf("[%s] OCO %s dilaporkan terisi tapi terjual 0 (sisa saldo %.6f), lanjut pantau", symbol, leg, actual)
				continue
			}
			log.Printf("[%s] OCO %s terisi, terjual %.6f (sisa saldo %.6f)", symbol, leg, sold, actual)
			return qty - sold, nil
		}
		if (tpStatus == "canceled" && slStatus == "canceled") ||
			tpStatus == "failed" || slStatus == "failed" {
			// OCO berakhir tanpa satu leg pun terisi.
			actual, _ := baseBalance(ctx, c, symbol)
			sold := qty - actual
			if sold < 0 {
				sold = 0
			}
			if sold > qty {
				sold = qty
			}
			if sold >= qtyEpsilon {
				log.Printf("[%s] OCO berakhir tanpa leg terisi, tapi %.6f sudah terjual", symbol, sold)
				return qty - sold, nil
			}
			return qty, fmt.Errorf("OCO %s berakhir tanpa terisi (TP=%s SL=%s)", symbol, tpStatus, slStatus)
		}
		// Masih aktif (created/armed/running, atau satu leg canceled
		// karena leg satunya sedang berjalan): terus tunggu.
	}
}
