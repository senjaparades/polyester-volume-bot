package main

// cmd/convertidle: jual aset idle menjadi USDT via limit sell.
//
// "Idle" = saldo tersedia > 0 pada aset DI LUAR inventaris bot (BTC, SOL,
// ETH, XRP, BONK) dan USDT, DAN bot tidak punya open order apa pun untuk
// pair aset itu. Guard open-order ini penting: universe bot terbuka (top
// trend/gain/lose), jadi aset seperti TRX/XAUT bisa jadi posisi bot aktif
// — contoh nyata 10 Des 2026: seluruh TRX 2520,07 ada di open sell bot,
// XAUT ada open buy bot. Keduanya BUKAN idle dan TIDAK BOLEH disentuh.
//
// Pola mengikuti repo referensi LecialiArthelais/polyester-testnet
// bot/convert_claim.py: probe post-only di 2x best ask (di dry-run probe
// dilakukan via Orders.Preview yang read-only; di live via order asli yang
// langsung di-cancel), lalu limit sell di best bid (post_only=false).
//
// Default DRY-RUN: hanya tampilkan rencana + hasil probe policy, TIDAK ADA
// order yang dikirim. Live butuh flag -live DAN env POLYESTER_LIVE=1.
// Live TIDAK PERNAH dijalankan tanpa persetujuan DWI.
//
// TIDAK PERNAH: menyentuh BTC/SOL/ETH/XRP/BONK/USDT, withdraw, transfer,
// swap, atau market order. TIDAK PERNAH mencetak secret/key.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/convertidle                  # dry-run (rencana + probe policy)
//   go run ./cmd/convertidle -probe-only      # hanya probe policy per pair
//   go run ./cmd/convertidle -asset HYPE      # hanya satu aset
//   POLYESTER_LIVE=1 go run ./cmd/convertidle -live   # LIVE (butuh izin DWI)

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"log"
	"math/big"
	"os"
		"regexp"
	"sort"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[\"'](.*)[\"']\s*$`)

// Aset yang TIDAK BOLEH disentuh: inventaris bot + USDT.
var protectedAssets = map[string]bool{
	"BTC": true, "SOL": true, "ETH": true, "XRP": true, "BONK": true, "USDT": true,
}

const convertPrefix = "convertidle-"

func loadSecrets(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		log.Fatalf("buka secrets: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		m := secretLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, k := range []string{"deadline_exceeded", "timeout", "timed out", "connection reset", "temporarily unavailable", "eof", "service is starting"} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

// retry3 menjalankan fn sampai 3x percobaan untuk error retryable.
func retry3(what string, fn func() error) error {
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		err = fn()
		if err == nil {
			return nil
		}
		if !isRetryable(err) || attempt == 3 {
			return fmt.Errorf("%s: %w", what, err)
		}
		log.Printf("%s gagal (percobaan %d/3, retry): %v", what, attempt, err)
		time.Sleep(time.Duration(attempt*2) * time.Second)
	}
	return err
}

func parseRat(s string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return nil, fmt.Errorf("angka tidak valid: %q", s)
	}
	return r, nil
}

func decimalsOf(s string) int {
	if i := strings.Index(s, "."); i >= 0 {
		return len(s) - i - 1
	}
	return 0
}

// fmtRat mencetak pecahan dengan desimal secukupnya (tanpa nol di ujung).
func fmtRat(r *big.Rat, decimals int) string {
	if r == nil {
		return "0"
	}
	s := r.FloatString(decimals)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

func snapDown(v, step *big.Rat) *big.Rat {
	if step == nil || step.Sign() <= 0 {
		return new(big.Rat).Set(v)
	}
	q := new(big.Rat).Quo(v, step)
	floor := new(big.Int).Quo(q.Num(), q.Denom())
	return new(big.Rat).Mul(new(big.Rat).SetInt(floor), step)
}

func snapUp(v, step *big.Rat) *big.Rat {
	if step == nil || step.Sign() <= 0 {
		return new(big.Rat).Set(v)
	}
	q := new(big.Rat).Quo(v, step)
	num, den := q.Num(), q.Denom()
	ceil := new(big.Int).Quo(num, den)
	if new(big.Int).Rem(num, den).Sign() != 0 && v.Sign() > 0 {
		ceil.Add(ceil, big.NewInt(1))
	}
	return new(big.Rat).Mul(new(big.Rat).SetInt(ceil), step)
}

func isPolicyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, k := range []string{"policy", "denied", "permission", "not allowed", "unauthorized", "forbidden", "not permitted"} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%x", b)
}

func bestBidAsk(ctx context.Context, c *polyester.Client, symbol string) (bid, ask string, err error) {
	err = retry3("baca orderbook "+symbol, func() error {
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		book, berr := c.Orderbook.Get(kctx, symbol, 0)
		if berr != nil {
			return berr
		}
		if !book.Available || len(book.Bids) == 0 || len(book.Asks) == 0 {
			return fmt.Errorf("orderbook %s kosong/belum tersedia", symbol)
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
		bid, ask = bestBid.Price.Format(), bestAsk.Price.Format()
		return nil
	})
	return bid, ask, err
}

// openOrderSymbols mengembalikan himpunan simbol yang punya open order
// (paginasi penuh), untuk guard idle.
func openOrderSymbols(ctx context.Context, c *polyester.Client) (map[string]bool, error) {
	out := map[string]bool{}
	limit := 100
	var pageToken *string
	err := retry3("baca open order", func() error {
		out = map[string]bool{}
		pageToken = nil
		for {
			kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			res, lerr := c.Orders.ListOpen(kctx, nil, nil, pageToken, &limit, false, false, nil)
			cancel()
			if lerr != nil {
				return lerr
			}
			for _, o := range res.Orders {
				if s := c.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
					out[*s] = true
				}
			}
			if res.NextPageToken == "" {
				return nil
			}
			pageToken = &res.NextPageToken
		}
	})
	return out, err
}

func cancelMyOpenOrders(ctx context.Context, c *polyester.Client, symbol string) {
	limit := 100
	var pageToken *string
	for {
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := c.Orders.ListOpen(kctx, nil, nil, pageToken, &limit, false, false, nil)
		cancel()
		if err != nil {
			log.Printf("cancel %s: baca open order gagal: %v", symbol, err)
			return
		}
		for _, o := range res.Orders {
			if !strings.HasPrefix(o.ClientOrderID, convertPrefix) {
				continue
			}
			s := c.Catalogs.SymbolForSymbolID(o.SymbolID)
			if symbol != "" && (s == nil || *s != symbol) {
				continue
			}
			kctx2, cancel2 := context.WithTimeout(ctx, 15*time.Second)
			_, cerr := c.Orders.Cancel(kctx2, nil, models.OrderKeyByID(o.OrderID), s, nil, nil)
			cancel2()
			if cerr != nil {
				log.Printf("cancel %s oid=%s gagal: %v", symbol, o.OrderID, cerr)
			} else {
				log.Printf("cancel %s oid=%s OK", symbol, o.OrderID)
			}
		}
		if res.NextPageToken == "" {
			return
		}
		pageToken = &res.NextPageToken
	}
}

type assetPlan struct {
	asset     string
	symbol    string
	available *big.Rat
	bestBid   *big.Rat
	estUSD    *big.Rat
	status    string
}

func main() {
	log.SetFlags(log.LstdFlags)
	live := false
	probeOnly := false
	onlyAsset := ""
	for i := 1; i < len(os.Args); i++ {
		switch os.Args[i] {
		case "-live":
			live = true
		case "-probe-only":
			probeOnly = true
		case "-asset":
			if i+1 < len(os.Args) {
				i++
				onlyAsset = strings.ToUpper(strings.TrimSpace(os.Args[i]))
			}
		}
	}
	if live && os.Getenv("POLYESTER_LIVE") != "1" {
		log.Fatal("mode live butuh POLYESTER_LIVE=1 + flag -live (pengaman ganda).")
	}
	if live {
		fmt.Println("MODE LIVE — order akan dikirim. Pastikan DWI sudah menyetujui.")
	} else {
		fmt.Println("DRY-RUN — tidak ada order yang dikirim.")
	}

	sec := loadSecrets("../secrets.ps1")
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	keyID := sec["POLYESTER_API_KEY_ID"]
	privKey := sec["POLYESTER_API_PRIVATE_KEY"]
	if accountID == "" || keyID == "" || privKey == "" {
		log.Fatal("secrets.ps1 tidak lengkap (butuh ACCOUNT_ID, API_KEY_ID, API_PRIVATE_KEY)")
	}
	// Key ID hanya ditampilkan sebagian (tidak pernah penuh).
	shownKey := keyID
	if len(keyID) > 10 {
		shownKey = keyID[:4] + "..." + keyID[len(keyID)-4:]
	}
	fmt.Printf("akun: %s, key: %s\n", accountID, shownKey)

	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         keyID,
		APIPrivateKey:    auth.NewSecret(privKey),
		DefaultAccountID: &accountID,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}
	if err := client.WaitForFundingCatalog(ctx); err != nil {
		log.Printf("funding catalog: %v (nama aset mungkin kosong)", err)
	}

	// Peta ledger ID -> nama aset (seperti rawbal; butuh funding catalog).
	knownAssets := []string{"USDT", "BTC", "ETH", "LTC", "SOL", "BONK", "DOGE", "XRP", "POL", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH", "SHIB", "WLD"}
	assetName := map[uint32]string{}
	for _, a := range knownAssets {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil {
			assetName[*id] = a
		}
	}

	// Guard: simbol yang punya open order (posisi bot aktif).
	openSyms, err := openOrderSymbols(ctx, client)
	if err != nil {
		log.Fatalf("guard open order gagal: %v", err)
	}

	// Saldo tersedia (available = bisa dijual) + saldo trading (total, termasuk
	// yang terkunci di open order) — untuk membedakan "idle" vs "posisi bot".
	var balances []struct {
		asset   string
		avail   *big.Rat
		trading *big.Rat
	}
	err = retry3("baca saldo", func() error {
		balances = nil
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, berr := client.Balances.List(kctx, "main", nil)
		if berr != nil {
			return berr
		}
		for _, b := range res.Balances {
			name := assetName[b.AssetID]
			if name == "" {
				continue
			}
			rawAvail := strings.TrimSpace(b.Available)
			if rawAvail == "" {
				rawAvail = "0"
			}
			sAvail, ferr := codecs.FormatLedgerU128(rawAvail, codecs.LedgerScale)
			if ferr != nil {
				continue
			}
			qtyAvail, perr := parseRat(sAvail)
			if perr != nil {
				continue
			}
			rawTrading := strings.TrimSpace(b.Trading)
			if rawTrading == "" {
				rawTrading = "0"
			}
			sTrading, ferr := codecs.FormatLedgerU128(rawTrading, codecs.LedgerScale)
			if ferr != nil {
				continue
			}
			qtyTrading, perr := parseRat(sTrading)
			if perr != nil {
				continue
			}
			if qtyAvail.Sign() <= 0 && qtyTrading.Sign() <= 0 {
				continue
			}
			balances = append(balances, struct {
				asset   string
				avail   *big.Rat
				trading *big.Rat
			}{name, qtyAvail, qtyTrading})
		}
		return nil
	})
	if err != nil {
		log.Fatal(err)
	}

	var usdtBefore *big.Rat
	for _, b := range balances {
		if b.asset == "USDT" {
			usdtBefore = b.avail
		}
	}
	if usdtBefore == nil {
		usdtBefore = big.NewRat(0, 1)
	}
	fmt.Printf("USDT tersedia sebelum: $%s\n", fmtRat(usdtBefore, 2))

	plans := []assetPlan{}
	totalEst := big.NewRat(0, 1)
	for _, b := range balances {
		asset := b.asset
		if onlyAsset != "" && asset != onlyAsset {
			continue
		}
		symbol := asset + "-USDT"
		if b.avail.Sign() <= 0 {
			// Saldo trading > 0 tapi available 0 = seluruhnya terkunci di
			// open order bot (bukan idle, tidak bisa di-convert).
			if b.trading.Sign() > 0 && !protectedAssets[asset] {
				status := "TERKUNCI — seluruh saldo di open order bot (bukan idle)"
				if !openSyms[symbol] {
					status = "TERKUNCI — trading > 0 tapi available 0, tanpa open order terlihat (cek manual)"
				}
				plans = append(plans, assetPlan{asset: asset, symbol: symbol, available: b.avail, estUSD: big.NewRat(0, 1), status: status})
			}
			continue
		}
		if protectedAssets[asset] {
			continue
		}
		plan := assetPlan{asset: asset, symbol: symbol, available: b.avail, estUSD: big.NewRat(0, 1)}
		if openSyms[symbol] {
			plan.status = "DILEWATI — bot punya open order di pair ini (posisi aktif, bukan idle)"
			plans = append(plans, plan)
			continue
		}
		rules, ok := client.Catalogs.PairConstraintsForSymbol(symbol)
		if !ok {
			plan.status = "tidak-ada-pair di katalog, dilewati"
			plans = append(plans, plan)
			continue
		}
		bidS, askS, err := bestBidAsk(ctx, client, symbol)
		if err != nil {
			plan.status = "book gagal dibaca: " + err.Error()
			plans = append(plans, plan)
			continue
		}
		bid, _ := parseRat(bidS)
		ask, _ := parseRat(askS)
		plan.bestBid = bid
		step, _ := parseRat(rules.StepSize)
		minQty, _ := parseRat(rules.MinQtyBase)
		minNotional, _ := parseRat(rules.MinNotionalQuote)
		tick, _ := parseRat(rules.TickSize)

		// Qty jual: seluruh saldo tersedia, dibulatkan ke bawah ke step.
		qty := snapDown(b.avail, step)
		if qty.Cmp(minQty) < 0 {
			plan.status = "dust-di-bawah-minimum (qty setelah snap " + fmtRat(qty, decimalsOf(rules.StepSize)) + " < min " + rules.MinQtyBase + "), dibiarkan"
			plans = append(plans, plan)
			continue
		}
		est := new(big.Rat).Mul(qty, bid)
		if est.Cmp(minNotional) < 0 {
			plan.status = "di-bawah-min-notional ($" + fmtRat(est, 2) + " < $" + rules.MinNotionalQuote + "), dibiarkan"
			plans = append(plans, plan)
			continue
		}
		plan.estUSD = est
		totalEst.Add(totalEst, est)

		// Probe policy: post-only di 2x best ask.
		probePrice := snapUp(new(big.Rat).Mul(ask, big.NewRat(2, 1)), tick)
		needQty := new(big.Rat).Quo(minNotional, probePrice)
		probeQty := snapUp(maxRat(minQty, needQty), step)
		probeQtyS := fmtRat(probeQty, decimalsOf(rules.StepSize))
		probePriceS := fmtRat(probePrice, decimalsOf(rules.TickSize))
		cid := convertPrefix + asset + "-probe-" + randHex(4)
		probeReq := models.CreateOrderRequest{
			Symbol: &symbol, Side: "sell", OrderType: "limit",
			TIF: strPtr("gtc"), Qty: models.QtyFromDecimal(probeQtyS),
			Price: ptrPrice(probePriceS), PostOnly: true, ClientOrderID: &cid,
		}
		if live {
			// Probe asli + cancel segera.
			placedID := ""
			perr := retry3("probe "+symbol, func() error {
				kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				res, cerr := client.Orders.Create(kctx, probeReq, nil)
				if cerr != nil {
					return cerr
				}
				placedID = res.OrderID
				return nil
			})
			if perr != nil {
				if isPolicyError(perr) {
					plan.status = "probe-BLOCKED (policy key tidak membolehkan pair ini)"
				} else {
					plan.status = "probe-error: " + perr.Error()
				}
				plans = append(plans, plan)
				continue
			}
			kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, cerr := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(placedID), &symbol, nil, nil)
			cancel()
			if cerr != nil {
				log.Printf("probe %s: cancel %s gagal: %v (order mungkin sudah terminal)", symbol, placedID, cerr)
			}
			plan.status = "probe-ok"
		} else {
			// Dry-run / probe-only: Preview (read-only, tanpa order).
			perr := retry3("preview probe "+symbol, func() error {
				kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
				defer cancel()
				_, perr := client.Orders.Preview(kctx, probeReq, nil)
				return perr
			})
			if perr != nil {
				if isPolicyError(perr) {
					plan.status = "probe-BLOCKED (policy key tidak membolehkan pair ini)"
				} else {
					plan.status = "probe-error: " + perr.Error()
				}
				plans = append(plans, plan)
				continue
			}
			plan.status = "probe-ok (via Preview)"
		}
		if probeOnly {
			plans = append(plans, plan)
			continue
		}
		if !live {
			plan.status += " — dry-run: akan dijual " + fmtRat(qty, decimalsOf(rules.StepSize)) + " @ " + bidS + " (~$" + fmtRat(est, 2) + ")"
			plans = append(plans, plan)
			continue
		}
		// LIVE: jual di best bid, post_only=false (taker, langsung fill).
		sold, status := convertLive(ctx, client, symbol, asset, qty, bid, rules, step, minQty, minNotional)
		plan.status = status
		_ = sold
		plans = append(plans, plan)
	}

	sort.Slice(plans, func(i, j int) bool { return plans[i].asset < plans[j].asset })
	fmt.Println("=== RENCANA / HASIL CONVERT ===")
	for _, p := range plans {
		est := ""
		if p.estUSD != nil && p.estUSD.Sign() > 0 {
			est = fmt.Sprintf(" | perkiraan $%s", fmtRat(p.estUSD, 2))
		}
		fmt.Printf("%-6s %-10s tersedia=%s%s | %s\n", p.asset, p.symbol, fmtRat(p.available, 6), est, p.status)
	}
	fmt.Printf("TOTAL perkiraan: $%s\n", fmtRat(totalEst, 2))
	if live {
		// USDT sesudah.
		var usdtAfter *big.Rat
		_ = retry3("baca saldo akhir", func() error {
			kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			res, berr := client.Balances.List(kctx, "main", nil)
			if berr != nil {
				return berr
			}
			for _, b := range res.Balances {
				if assetName[b.AssetID] == "USDT" {
					raw := strings.TrimSpace(b.Available)
					if raw == "" {
						raw = "0"
					}
					s, ferr := codecs.FormatLedgerU128(raw, codecs.LedgerScale)
					if ferr == nil {
						usdtAfter, _ = parseRat(s)
					}
				}
			}
			return nil
		})
		if usdtAfter != nil {
			delta := new(big.Rat).Sub(usdtAfter, usdtBefore)
			fmt.Printf("USDT sesudah: $%s (delta $%s)\n", fmtRat(usdtAfter, 2), fmtRat(delta, 2))
		}
		cancelMyOpenOrders(ctx, client, "")
	}
	if !live {
		fmt.Println("DRY-RUN — tidak ada order yang dikirim.")
	}
}

func maxRat(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) >= 0 {
		return a
	}
	return b
}

func strPtr(s string) *string { return &s }

func ptrPrice(s string) *models.PriceInput {
	p := models.PriceFromDecimal(s)
	return &p
}

// convertLive menjual qty di best bid (taker), lalu cek sisa setelah 30 detik.
// Mengembalikan qty yang terjual (perkiraan dari selisih saldo) dan status.
func convertLive(ctx context.Context, c *polyester.Client, symbol, asset string, qty, bid *big.Rat, rules models.PairConstraints, step, minQty, minNotional *big.Rat) (*big.Rat, string) {
	qtyS := fmtRat(qty, decimalsOf(rules.StepSize))
	priceS := fmtRat(bid, decimalsOf(rules.TickSize))
	cid := convertPrefix + asset + "-sell1-" + randHex(4)
	req := models.CreateOrderRequest{
		Symbol: &symbol, Side: "sell", OrderType: "limit",
		TIF: strPtr("gtc"), Qty: models.QtyFromDecimal(qtyS),
		Price: ptrPrice(priceS), PostOnly: false, ClientOrderID: &cid,
	}
	var placed string
	err := retry3("jual "+symbol, func() error {
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, cerr := c.Orders.Create(kctx, req, nil)
		if cerr != nil {
			return cerr
		}
		placed = res.OrderID
		return nil
	})
	if err != nil {
		return big.NewRat(0, 1), "order-ditolak: " + err.Error()
	}
	log.Printf("%s: SELL %s @ %s terkirim (oid=%s), tunggu 30 dtk...", symbol, qtyS, priceS, placed)
	time.Sleep(30 * time.Second)

	// Baca sisa saldo.
	remaining := readAvail(ctx, c, asset)
	if remaining == nil {
		return big.NewRat(0, 1), "terkirim (oid=" + placed + "), sisa saldo tidak terbaca"
	}
	sold := new(big.Rat).Sub(qty, remaining)
	if sold.Sign() < 0 {
		sold = big.NewRat(0, 1)
	}
	// Sisa masih berarti -> cancel order convert lama, coba sekali lagi.
	if remaining.Cmp(minQty) >= 0 {
		remUSD := new(big.Rat).Mul(remaining, bid)
		if remUSD.Cmp(minNotional) >= 0 {
			log.Printf("%s: sisa %s masih berarti, cancel order lama + percobaan ke-2", symbol, fmtRat(remaining, 6))
			cancelMyOpenOrders(ctx, c, symbol)
			qty2 := snapDown(remaining, step)
			qty2S := fmtRat(qty2, decimalsOf(rules.StepSize))
			bid2S, _, berr := bestBidAsk(ctx, c, symbol)
			if berr == nil {
				cid2 := convertPrefix + asset + "-sell2-" + randHex(4)
				req2 := models.CreateOrderRequest{
					Symbol: &symbol, Side: "sell", OrderType: "limit",
					TIF: strPtr("gtc"), Qty: models.QtyFromDecimal(qty2S),
					Price: ptrPrice(bid2S), PostOnly: false, ClientOrderID: &cid2,
				}
				_ = retry3("jual ulang "+symbol, func() error {
					kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
					defer cancel()
					_, cerr := c.Orders.Create(kctx, req2, nil)
					return cerr
				})
				time.Sleep(30 * time.Second)
				rem2 := readAvail(ctx, c, asset)
				if rem2 != nil {
					sold2 := new(big.Rat).Sub(remaining, rem2)
					if sold2.Sign() > 0 {
						sold.Add(sold, sold2)
					}
					remaining = rem2
				}
			}
		}
	}
	if remaining.Cmp(minQty) < 0 {
		return sold, "selesai (terjual ~" + fmtRat(sold, 6) + ", sisa dust " + fmtRat(remaining, 6) + ")"
	}
	return sold, "selesai-sebagian (terjual ~" + fmtRat(sold, 6) + ", sisa " + fmtRat(remaining, 6) + ")"
}

func readAvail(ctx context.Context, c *polyester.Client, asset string) *big.Rat {
	var out *big.Rat
	_ = retry3("baca saldo "+asset, func() error {
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, berr := c.Balances.List(kctx, "main", nil)
		if berr != nil {
			return berr
		}
		for _, b := range res.Balances {
			name := ""
			if id := c.Catalogs.LedgerIDForAsset(asset); id != nil && *id == b.AssetID {
				name = asset
			}
			if name == "" {
				continue
			}
			raw := strings.TrimSpace(b.Available)
			if raw == "" {
				raw = "0"
			}
			s, ferr := codecs.FormatLedgerU128(raw, codecs.LedgerScale)
			if ferr != nil {
				return ferr
			}
			out, _ = parseRat(s)
			return nil
		}
		return fmt.Errorf("aset %s tidak ditemukan di saldo", asset)
	})
	return out
}
