package main

// sellall: likuidasi SEMUA aset kripto ke USDT di harga pasar.
// 1. Batalkan semua open SELL order (supaya posisi bebas dijual pasar).
// 2. Baca saldo Trading; untuk tiap aset non-USDT yang nilainya >= $1,
//    jual 99.5% di best bid (limit marketable, postOnly=false).
// 3. Aset tanpa pair USDT / tidak dikenal / debu (< $1) dilewati dan dilaporkan.
// Flag: --dry hanya mencetak rencana tanpa membatalkan/menjual.
// PERINGATAN: ini menjual SEMUA kripto. Hanya jalankan atas perintah eksplisit.
import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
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

var knownAssets = []string{"BTC", "ETH", "LTC", "SOL", "BONK", "POL", "DOGE", "XRP", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH"}

func main() {
	dry := flag.Bool("dry", false, "hanya cetak rencana, jangan batalkan/jual")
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
	if err := client.WaitForFundingCatalog(ctx); err != nil {
		log.Printf("funding catalog: %v", err)
	}
	// Peta asset_id -> simbol.
	assetName := map[uint32]string{}
	for _, a := range knownAssets {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil {
			assetName[*id] = a
		}
	}
	if id := client.Catalogs.LedgerIDForAsset("USDT"); id != nil {
		assetName[*id] = "USDT"
	}
	usdtID := uint32(0)
	for id, name := range assetName {
		if name == "USDT" {
			usdtID = id
		}
	}

	// 1. Batalkan semua open SELL order.
	orders, err := client.Orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Fatalf("ListOpen: %v", err)
	}
	nSell, nBuy := 0, 0
	for _, o := range orders.Orders {
		symPtr := client.Catalogs.SymbolForSymbolID(o.SymbolID)
		sym := ""
		if symPtr != nil {
			sym = *symPtr
		}
		qtyStr, _ := o.LeavesQty.Format()
		priceStr := o.Price.Format()
		if strings.EqualFold(o.Side, "sell") {
			nSell++
			if *dry {
				fmt.Printf("[DRY] batal sell %s qty=%s @%s oid=%s\n", sym, qtyStr, priceStr, o.OrderID)
				continue
			}
			kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, cerr := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(o.OrderID), &sym, nil, nil)
			cancel()
			if cerr != nil {
				fmt.Printf("[GAGAL] batal sell %s oid=%s: %v\n", sym, o.OrderID, cerr)
			} else {
				fmt.Printf("[OK] batal sell %s qty=%s @%s oid=%s\n", sym, qtyStr, priceStr, o.OrderID)
			}
		} else {
			nBuy++
			fmt.Printf("[INFO] open BUY dibiarkan: %s qty=%s @%s oid=%s\n", sym, qtyStr, priceStr, o.OrderID)
		}
	}
	fmt.Printf("open order: %d sell dibatalkan, %d buy dibiarkan\n", nSell, nBuy)
	if !*dry && nSell > 0 {
		time.Sleep(3 * time.Second)
	}

	// 2. Baca saldo + jual tiap aset non-USDT.
	res, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("Balances.List: %v", err)
	}
	totalUSD := 0.0
	for _, b := range res.Balances {
		if b.AssetID == usdtID {
			s, _ := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
			fmt.Printf("[USDT] saldo bebas: %s\n", s)
			continue
		}
		name, ok := assetName[b.AssetID]
		if !ok {
			s, _ := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
			fmt.Printf("[LEWATI] asset_id=%d tidak dikenal, saldo=%s\n", b.AssetID, s)
			continue
		}
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			fmt.Printf("[LEWATI] %s: format saldo gagal: %v\n", name, ferr)
			continue
		}
		bal, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if bal <= 0 {
			continue
		}
		sym := name + "-USDT"
		// Best bid.
		bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(bctx, sym, 0)
		cancel()
		if berr != nil {
			fmt.Printf("[LEWATI] %s: baca orderbook gagal: %v\n", sym, berr)
			continue
		}
		if !book.Available || len(book.Bids) == 0 {
			fmt.Printf("[LEWATI] %s: orderbook tidak tersedia/kosong\n", sym)
			continue
		}
		bestBid := &book.Bids[0]
		for i := range book.Bids {
			if book.Bids[i].Price.Ticks() > bestBid.Price.Ticks() {
				bestBid = &book.Bids[i]
			}
		}
		bid, _ := strconv.ParseFloat(bestBid.Price.Format(), 64)
		if bid <= 0 {
			fmt.Printf("[LEWATI] %s: bid tidak valid\n", sym)
			continue
		}
		val := bal * bid
		if val < 1.0 {
			fmt.Printf("[LEWATI] %s: debu, saldo=%.6g nilai=$%.2f\n", sym, bal, val)
			continue
		}
		// Jual 99.5% (sisakan 0.5% untuk fee/pembulatan).
		// Qty HARUS kelipatan step size pair (kalau tidak, server menolak
		// "quantity does not align with the pair step size"). Bulatkan ke
		// BAWAH ke jumlah desimal yang diizinkan step size.
		qty := bal * 0.995
		decimals := 6
		if sc := client.Catalogs.QuantityScaleForAsset(name); sc != nil {
			decimals = *sc
		}
		if pc, ok := client.Catalogs.PairConstraintsForSymbol(sym); ok && pc.StepSize != "" {
			if dot := strings.Index(pc.StepSize, "."); dot >= 0 {
				stepDec := len(pc.StepSize) - dot - 1
				if stepDec < decimals {
					decimals = stepDec
				}
			} else {
				decimals = 0
			}
		}
		mult := math.Pow(10, float64(decimals))
		qty = math.Floor(qty*mult) / mult
		qtyStr := strconv.FormatFloat(qty, 'f', decimals, 64)
		// Hindari notasi ilmiah / nol.
		if q, _ := strconv.ParseFloat(qtyStr, 64); q <= 0 {
			fmt.Printf("[LEWATI] %s: qty hasil format 0\n", sym)
			continue
		}
		if *dry {
			fmt.Printf("[DRY] jual %s: qty=%s @bid %.6g nilai=$%.2f\n", sym, qtyStr, bid, val*0.995)
			totalUSD += val * 0.995
			continue
		}
		price := models.PriceFromDecimal(strconv.FormatFloat(bid, 'f', 10, 64))
		tif := "gtc"
		seq := time.Now().UnixNano()
		cid := fmt.Sprintf("slot-sellall-%d", seq)
		kctx, cancel2 := context.WithTimeout(ctx, 10*time.Second)
		ores, oerr := client.Orders.Create(kctx, models.CreateOrderRequest{
			Symbol:        &sym,
			Side:          "sell",
			OrderType:     "limit",
			TIF:           &tif,
			Qty:           models.QtyFromDecimal(qtyStr),
			Price:         &price,
			PostOnly:      false,
			ClientOrderID: &cid,
		}, nil)
		cancel2()
		if oerr != nil {
			fmt.Printf("[GAGAL] jual %s qty=%s: %v\n", sym, qtyStr, oerr)
			continue
		}
		fmt.Printf("[OK] jual %s qty=%s @%.6g oid=%s nilai~$%.2f\n", sym, qtyStr, bid, ores.OrderID, val*0.995)
		totalUSD += val * 0.995
	}
	fmt.Printf("TOTAL nilai jual (estimasi): $%.2f\n", totalUSD)
	_ = math.NaN
}
