package main

// liquidateall: batalkan semua open order, lalu jual saldo Available semua
// aset non-USDT yang dikenal ke USDT dengan limit IOC di best bid.
// Default dry-run. Live hanya dengan -live. Tidak mencetak kredensial.

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*["'](.*)["']\s*$`)
var assets = []string{"BTC", "ETH", "LTC", "SOL", "BONK", "POL", "DOGE", "XRP", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH", "SHIB", "WLD"}

func loadSecrets(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		log.Fatalf("buka secrets: %v", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if m := secretLine.FindStringSubmatch(strings.TrimSpace(sc.Text())); m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return new(big.Rat)
	}
	return r
}

func fmtRat(r *big.Rat) string {
	if r == nil || r.Sign() == 0 {
		return "0"
	}
	s := r.FloatString(18)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "" || s == "-" {
		return "0"
	}
	return s
}

func ledger(s string) *big.Rat {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	v, err := codecs.FormatLedgerU128(s, codecs.LedgerScale)
	if err != nil {
		return nil
	}
	return rat(v)
}

func snapDown(v, step *big.Rat) *big.Rat {
	if step == nil || step.Sign() <= 0 {
		return new(big.Rat).Set(v)
	}
	q := new(big.Rat).Quo(v, step)
	n := new(big.Int).Quo(q.Num(), q.Denom())
	return new(big.Rat).Mul(new(big.Rat).SetInt(n), step)
}

type bal struct {
	name      string
	id        uint32
	trading   *big.Rat
	funding   *big.Rat
	reserved  *big.Rat
	available *big.Rat
}

func balances(ctx context.Context, c *polyester.Client, names map[uint32]string) ([]bal, error) {
	kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		return nil, err
	}
	out := []bal{}
	for _, b := range res.Balances {
		name := names[b.AssetID]
		if name == "" {
			name = fmt.Sprintf("id=%d", b.AssetID)
		}
		tr, fu, re, av := ledger(b.Trading), ledger(b.Funding), ledger(b.Reserved), ledger(b.Available)
		if tr == nil {
			tr = new(big.Rat)
		}
		if fu == nil {
			fu = new(big.Rat)
		}
		if re == nil {
			re = new(big.Rat)
		}
		if av == nil {
			av = new(big.Rat).Sub(tr, re)
			if av.Sign() < 0 {
				av = new(big.Rat)
			}
		}
		out = append(out, bal{name, b.AssetID, tr, fu, re, av})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func printBalances(title string, bs []bal) {
	fmt.Println(title)
	for _, b := range bs {
		if b.trading.Sign() == 0 && b.funding.Sign() == 0 && b.reserved.Sign() == 0 && b.available.Sign() == 0 {
			continue
		}
		fmt.Printf("  %-8s trading=%s funding=%s reserved=%s available=%s\n", b.name, fmtRat(b.trading), fmtRat(b.funding), fmtRat(b.reserved), fmtRat(b.available))
	}
}

func openOrders(ctx context.Context, c *polyester.Client) ([]models.Order, error) {
	out := []models.Order{}
	limit := 100
	var tok *string
	for {
		kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		res, err := c.Orders.ListOpen(kctx, nil, nil, tok, &limit, false, false, nil)
		cancel()
		if err != nil {
			return nil, err
		}
		out = append(out, res.Orders...)
		if res.NextPageToken == "" {
			return out, nil
		}
		tok = &res.NextPageToken
	}
}

func symOf(c *polyester.Client, o models.Order) string {
	if s := c.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
		return *s
	}
	return fmt.Sprintf("symbol_id=%d", o.SymbolID)
}

func bestBid(ctx context.Context, c *polyester.Client, sym string) (*big.Rat, string, error) {
	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	book, err := c.Orderbook.Get(kctx, sym, 0)
	if err != nil {
		return nil, "", err
	}
	if !book.Available || len(book.Bids) == 0 {
		return nil, "", fmt.Errorf("orderbook kosong/belum tersedia")
	}
	best := book.Bids[0]
	for _, l := range book.Bids[1:] {
		if l.Price.Ticks() > best.Price.Ticks() {
			best = l
		}
	}
	return rat(best.Price.Format()), best.Price.Format(), nil
}

func waitOrder(ctx context.Context, c *polyester.Client, oid string) (*models.Order, error) {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		res, err := c.Orders.Get(kctx, nil, models.OrderKeyByID(oid), nil, false, false)
		cancel()
		if err == nil && res.Order != nil {
			st := strings.ToLower(res.Order.Status)
			if st != "working" && st != "open" && st != "pending" && st != "partially_filled" && st != "partial" {
				return res.Order, nil
			}
		} else if err != nil {
			lastErr = err
		}
		time.Sleep(time.Second)
	}
	return nil, fmt.Errorf("order %s belum terminal: %v", oid, lastErr)
}

func main() {
	live := flag.Bool("live", false, "eksekusi sungguhan")
	tryBelowMin := flag.Bool("try-below-min", false, "tetap coba order di bawah minimum katalog")
	flag.Parse()
	sec := loadSecrets("../secrets.ps1")
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         sec["POLYESTER_API_KEY_ID"],
		APIPrivateKey:    auth.NewSecret(sec["POLYESTER_API_PRIVATE_KEY"]),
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
	_ = client.WaitForFundingCatalog(ctx)
	names := map[uint32]string{}
	for _, a := range append([]string{"USDT"}, assets...) {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil {
			names[*id] = a
		}
	}

	orders, err := openOrders(ctx, client)
	if err != nil {
		log.Fatalf("ListOpen: %v", err)
	}
	fmt.Printf("ORDER TERBUKA AWAL: %d\n", len(orders))
	for _, o := range orders {
		q, _ := o.LeavesQty.Format()
		fmt.Printf("  %s %s leaves=%s harga=%s oid=%s\n", symOf(client, o), o.Side, q, o.Price.Format(), o.OrderID)
		if !*live {
			continue
		}
		sym := symOf(client, o)
		kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		_, cerr := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(o.OrderID), &sym, nil, nil)
		cancel()
		if cerr != nil {
			fmt.Printf("  [GAGAL BATAL] %s %s: %v\n", sym, o.OrderID, cerr)
		} else {
			fmt.Printf("  [BATAL OK] %s %s\n", sym, o.OrderID)
		}
	}
	if *live && len(orders) > 0 {
		for i := 0; i < 15; i++ {
			time.Sleep(2 * time.Second)
			left, lerr := openOrders(ctx, client)
			if lerr == nil && len(left) == 0 {
				break
			}
			if i == 14 {
				fmt.Printf("[PERINGATAN] order terbuka sesudah batal: %d err=%v\n", len(left), lerr)
			}
		}
	}

	bs, err := balances(ctx, client, names)
	if err != nil {
		log.Fatalf("Balances: %v", err)
	}
	printBalances("SALDO SEBELUM JUAL:", bs)

	for _, b := range bs {
		if b.name == "USDT" || strings.HasPrefix(b.name, "id=") || b.available.Sign() <= 0 {
			if strings.HasPrefix(b.name, "id=") && b.available.Sign() > 0 {
				fmt.Printf("[LEWATI] %s available=%s tidak dikenal\n", b.name, fmtRat(b.available))
			}
			continue
		}
		sym := b.name + "-USDT"
		remaining := new(big.Rat).Set(b.available)
		for round := 1; round <= 20 && remaining.Sign() > 0; round++ {
			bid, bidStr, berr := bestBid(ctx, client, sym)
			if berr != nil {
				fmt.Printf("[GAGAL] %s orderbook: %v\n", sym, berr)
				break
			}
			pc, ok := client.Catalogs.PairConstraintsForSymbol(sym)
			step := rat("0.000001")
			minQty := new(big.Rat)
			minNotional := new(big.Rat)
			if ok {
				if pc.StepSize != "" {
					step = rat(pc.StepSize)
				}
				minQty = rat(pc.MinQtyBase)
				minNotional = rat(pc.MinNotionalQuote)
			}
			qty := snapDown(remaining, step)
			notional := new(big.Rat).Mul(qty, bid)
			if qty.Sign() <= 0 || (!*tryBelowMin && (qty.Cmp(minQty) < 0 || notional.Cmp(minNotional) < 0)) {
				fmt.Printf("[SISA DEBU] %s available=%s qtyStep=%s bid=%s nilai~%s minQty=%s minNotional=%s\n", sym, fmtRat(remaining), fmtRat(qty), bidStr, fmtRat(notional), fmtRat(minQty), fmtRat(minNotional))
				break
			}
			if !*live {
				fmt.Printf("[DRY] jual %s qty=%s @bid %s nilai~%s\n", sym, fmtRat(qty), bidStr, fmtRat(notional))
				break
			}
			// Coba qty penuh; bila insufficient karena fee/pembulatan, turun bertahap.
			sold := false
			for _, pct := range []float64{1, 0.995, 0.99, 0.98} {
				tryQty := snapDown(new(big.Rat).Mul(remaining, rat(strconv.FormatFloat(pct, 'f', 4, 64))), step)
				if tryQty.Sign() <= 0 || (!*tryBelowMin && tryQty.Cmp(minQty) < 0) {
					continue
				}
				tif := "ioc"
				price := models.PriceFromDecimal(bidStr)
				cid := fmt.Sprintf("liq-%d", time.Now().UnixNano())
				kctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				res, oerr := client.Orders.Create(kctx, models.CreateOrderRequest{
					Symbol: &sym, Side: "sell", OrderType: "limit", TIF: &tif,
					Qty: models.QtyFromDecimal(fmtRat(tryQty)), Price: &price,
					PostOnly: false, ClientOrderID: &cid,
				}, nil)
				cancel()
				if oerr != nil {
					fmt.Printf("[GAGAL] jual %s qty=%s pct=%.3f: %v\n", sym, fmtRat(tryQty), pct, oerr)
					if strings.Contains(strings.ToLower(oerr.Error()), "insufficient") {
						continue
					}
					break
				}
				o, werr := waitOrder(ctx, client, res.OrderID)
				if werr != nil {
					fmt.Printf("[BELUM PASTI] jual %s oid=%s: %v\n", sym, res.OrderID, werr)
					sold = true // jangan kirim ulang membabi buta
					remaining = new(big.Rat)
					break
				}
				cum, _ := o.CumQty.Format()
				avg := o.AvgPx.Format()
				fmt.Printf("[HASIL] jual %s oid=%s status=%s terisi=%s avg=%s\n", sym, res.OrderID, o.Status, cum, avg)
				remaining.Sub(remaining, rat(cum))
				if remaining.Sign() < 0 {
					remaining = new(big.Rat)
				}
				sold = true
				break
			}
			if !sold {
				break
			}
			// Segarkan saldo aset ini sebelum ronde berikutnya.
			time.Sleep(time.Second)
			nbs, nerr := balances(ctx, client, names)
			if nerr == nil {
				for _, nb := range nbs {
					if nb.id == b.id {
						remaining = new(big.Rat).Set(nb.available)
					}
				}
			}
			_ = math.NaN
		}
	}

	if *live {
		time.Sleep(3 * time.Second)
	}
	bs, err = balances(ctx, client, names)
	if err != nil {
		log.Fatalf("Balances akhir: %v", err)
	}
	printBalances("SALDO AKHIR:", bs)
	orders, err = openOrders(ctx, client)
	if err != nil {
		log.Fatalf("ListOpen akhir: %v", err)
	}
	fmt.Printf("ORDER TERBUKA AKHIR: %d\n", len(orders))
	for _, o := range orders {
		q, _ := o.LeavesQty.Format()
		fmt.Printf("  %s %s leaves=%s harga=%s oid=%s status=%s\n", symOf(client, o), o.Side, q, o.Price.Format(), o.OrderID, o.Status)
	}
}
