// sweepstale: jual pasar posisi yang sell-nya sudah lebih tua dari ambang
// (default 30 menit, SELL_TIMEOUT_MIN). Dipakai saat timeout jual 30 menit
// di bot tidak jalan — mis. instance yang pasang sell mati (VM diganti)
// sebelum timeout-nya sempat jalan, sehingga sell nyangkut di floor selamanya.
// Cara kerja: daftar order terbuka -> cari SELL yang umur > ambang (waktu
// pasang dibaca dari ClientOrderID slot-sell-<unixnano>-<seq>) -> batalkan
// sell-nya -> jual pasar saldonya (marketable limit di best bid).
// --dry hanya mencetak rencana. Read-only kecuali aksi jualnya.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func loadSecrets(path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("baca secrets: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "$env:") {
			rest := strings.TrimPrefix(line, "$env:")
			parts := strings.SplitN(rest, "=", 2)
			if len(parts) == 2 {
				os.Setenv(strings.TrimSpace(parts[0]), strings.Trim(strings.TrimSpace(parts[1]), "\"'"))
			}
		}
	}
}

func placementTime(cid string) (time.Time, bool) {
	parts := strings.Split(cid, "-")
	if len(parts) < 3 {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(parts[len(parts)-2], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

var assetSym = map[uint32]string{1: "USDT", 2: "USDC", 3: "BTC", 4: "SOL", 5: "BNB", 6: "ETH", 7: "BONK", 17: "XRP", 18: "LTC", 19: "DOGE", 20: "BCH", 22: "AVAX", 23: "HYPE", 24: "POL", 25: "TRX", 26: "ETC", 40: "XAUT", 41: "SHIB", 42: "ARB", 43: "ZEC", 44: "WLD"}

// qtyDec adalah desimal qty per aset (dari PairConstraints / assetmap).
// Dipakai untuk membulatkan qty jual KE BAWAH supaya tidak ditolak exchange
// ("qty supports at most N decimal places").
var qtyDec = map[string]int{"BTC": 8, "ETH": 6, "LTC": 8, "SOL": 6, "BONK": 0, "POL": 6, "DOGE": 8, "XRP": 6, "HYPE": 6, "TRX": 6, "XAUT": 6, "ZEC": 8, "BNB": 6, "USDC": 6, "AVAX": 6, "ARB": 1}

func roundDownQty(qty float64, dec int) string {
	mult := 1.0
	for i := 0; i < dec; i++ {
		mult *= 10
	}
	v := float64(int(qty*mult)) / mult
	return strconv.FormatFloat(v, 'f', dec, 64)
}

func main() {
	dry := flag.Bool("dry", false, "hanya cetak rencana, jangan jual")
	ageMin := flag.Float64("age", 30, "ambang umur sell (menit)")
	syms := flag.String("symbols", "", "jual pasar langsung saldo simbol ini (pisah koma), lewati cek open sell — untuk yatim yang sell-nya sudah dibatalkan")
	flag.Parse()
	loadSecrets("../secrets.ps1")
	accountID := os.Getenv("POLYESTER_ACCOUNT_ID")
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         os.Getenv("POLYESTER_API_KEY_ID"),
		APIPrivateKey:    auth.NewSecret(os.Getenv("POLYESTER_API_PRIVATE_KEY")),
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
	orders, err := client.Orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Fatalf("ListOpen: %v", err)
	}
	now := time.Now()
	type stale struct {
		sym, oid, cid, qty, px string
		ageMin                  float64
	}
	var list []stale
	for _, o := range orders.Orders {
		if !strings.EqualFold(o.Side, "sell") {
			continue
		}
		symPtr := client.Catalogs.SymbolForSymbolID(o.SymbolID)
		if symPtr == nil {
			continue
		}
		pt, ok := placementTime(o.ClientOrderID)
		if !ok {
			continue
		}
		age := now.Sub(pt).Minutes()
		if age < *ageMin {
			continue
		}
		qty, _ := o.LeavesQty.Format()
		list = append(list, stale{sym: *symPtr, oid: o.OrderID, cid: o.ClientOrderID, qty: qty, px: o.Price.Format(), ageMin: age})
	}
	if *syms != "" {
		// Jalur langsung: jual pasar saldo simbol yang disebut (yatim).
		for _, sym := range strings.Split(*syms, ",") {
			sym = strings.TrimSpace(sym)
			if sym == "" {
				continue
			}
			base := strings.Split(sym, "-")[0]
			qty := balBySymDirect(client, ctx, base)
			if qty <= 0 {
				fmt.Printf("%s: saldo 0, lewati\n", sym)
				continue
			}
			marketSell(client, ctx, sym, qty, *dry)
		}
		return
	}
	if len(list) == 0 {
		fmt.Printf("tidak ada sell lebih tua dari %.0f menit\n", *ageMin)
		return
	}
	fmt.Printf("sell basi (>%.0f mnt): %d\n", *ageMin, len(list))
	for _, s := range list {
		fmt.Printf("  %-10s qty=%-14s @%s umur %.1f mnt oid=%s\n", s.sym, s.qty, s.px, s.ageMin, s.oid)
	}
	if *dry {
		fmt.Println("dry-run: tidak ada aksi")
		return
	}
	// Saldo trading saat ini (untuk qty jual pasar yang akurat).
	bal, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("Balances.List: %v", err)
	}
	balBySym := map[string]float64{}
	for _, b := range bal.Balances {
		sym, ok := assetSym[b.AssetID]
		if !ok {
			continue
		}
		v, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			continue
		}
		f, _ := strconv.ParseFloat(v, 64)
		balBySym[sym] = f
	}
	for _, s := range list {
		base := strings.Split(s.sym, "-")[0]
		// 1. Batalkan sell basi.
		sym := s.sym
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, cerr := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(s.oid), &sym, nil, nil)
		cancel()
		if cerr != nil {
			log.Printf("[%s] batal sell %s gagal: %v", s.sym, s.oid, cerr)
			continue
		}
		log.Printf("[%s] batal sell basi %s (umur %.1f mnt)", s.sym, s.oid, s.ageMin)
		// 2. Jual pasar saldo (99,5% supaya tidak mentok step-size/presisi).
		qty := balBySym[base] * 0.995
		if qty <= 0 {
			log.Printf("[%s] saldo 0, lewati", s.sym)
			continue
		}
		bctx, bcancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(bctx, s.sym, 0)
		bcancel()
		if berr != nil || !book.Available || len(book.Bids) == 0 {
			log.Printf("[%s] baca book gagal: %v", s.sym, berr)
			continue
		}
		bestBid := book.Bids[0].Price.Format()
		for _, l := range book.Bids {
			if l.Price.Format() > bestBid {
				bestBid = l.Price.Format()
			}
		}
		tif := "gtc"
		price := models.PriceFromDecimal(bestBid)
		cid := fmt.Sprintf("sweepstale-%d", time.Now().UnixNano())
		qtyStr := roundDownQty(qty, qtyDec[base])
		kctx3, cancel3 := context.WithTimeout(ctx, 10*time.Second)
		res, merr := client.Orders.Create(kctx3, models.CreateOrderRequest{
			Symbol:        &sym,
			Side:          "sell",
			OrderType:     "limit",
			TIF:           &tif,
			Qty:           models.QtyFromDecimal(qtyStr),
			Price:         &price,
			PostOnly:      false,
			ClientOrderID: &cid,
		}, nil)
		cancel3()
		if merr != nil {
			log.Printf("[%s] jual pasar gagal: %v", s.sym, merr)
			continue
		}
		log.Printf("[%s] jual pasar terkirim qty=%s @%s oid=%s", s.sym, qtyStr, bestBid, res.OrderID)
	}
	log.Println("selesai")
}

// balBySymDirect baca saldo trading satu aset dasar.
func balBySymDirect(client *polyester.Client, ctx context.Context, base string) float64 {
	bal, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		return 0
	}
	for _, b := range bal.Balances {
		sym, ok := assetSym[b.AssetID]
		if !ok || sym != base {
			continue
		}
		v, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			return 0
		}
		f, _ := strconv.ParseFloat(v, 64)
		return f * 0.995
	}
	return 0
}

// marketSell jual pasar (marketable limit di best bid) sejumlah qty.
func marketSell(client *polyester.Client, ctx context.Context, sym string, qty float64, dry bool) {
	base := strings.Split(sym, "-")[0]
	qtyStr := roundDownQty(qty, qtyDec[base])
	if dry {
		fmt.Printf("%s: dry-run jual pasar qty=%s\n", sym, qtyStr)
		return
	}
	bctx, bcancel := context.WithTimeout(ctx, 5*time.Second)
	book, berr := client.Orderbook.Get(bctx, sym, 0)
	bcancel()
	if berr != nil || !book.Available || len(book.Bids) == 0 {
		log.Printf("[%s] baca book gagal: %v", sym, berr)
		return
	}
	bestBid := book.Bids[0].Price.Format()
	for _, l := range book.Bids {
		if l.Price.Format() > bestBid {
			bestBid = l.Price.Format()
		}
	}
	tif := "gtc"
	price := models.PriceFromDecimal(bestBid)
	cid := fmt.Sprintf("sweepstale-%d", time.Now().UnixNano())
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	res, merr := client.Orders.Create(kctx, models.CreateOrderRequest{
		Symbol:        &sym,
		Side:          "sell",
		OrderType:     "limit",
		TIF:           &tif,
		Qty:           models.QtyFromDecimal(qtyStr),
		Price:         &price,
		PostOnly:      false,
		ClientOrderID: &cid,
	}, nil)
	cancel()
	if merr != nil {
		log.Printf("[%s] jual pasar gagal: %v", sym, merr)
		return
	}
	log.Printf("[%s] jual pasar terkirim qty=%s @%s oid=%s", sym, qtyStr, bestBid, res.OrderID)
}
