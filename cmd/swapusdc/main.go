package main

// swapusdc: tukar SEMUA saldo USDC ke USDT di harga pasar (pair USDC-USDT).
// Hanya menyentuh USDC — tidak membatalkan open order apa pun, tidak
// menyentuh aset lain, tidak mengubah strategi bot. Bot tetap jalan;
// USDT hasil swap otomatis jadi modal slot berikutnya.
// Flag: --dry hanya mencetak rencana tanpa memasang order.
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

func main() {
	dry := flag.Bool("dry", false, "hanya cetak rencana, jangan pasang order")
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

	// Baca saldo USDC + USDT (sebelum).
	usdcID := client.Catalogs.LedgerIDForAsset("USDC")
	usdtID := client.Catalogs.LedgerIDForAsset("USDT")
	if usdcID == nil || usdtID == nil {
		log.Fatal("asset USDC/USDT tidak ditemukan di katalog")
	}
	balRes, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("Balances.List: %v", err)
	}
	var usdcBal, usdtBal float64
	for _, b := range balRes.Balances {
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			continue
		}
		v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if b.AssetID == *usdcID {
			usdcBal = v
		}
		if b.AssetID == *usdtID {
			usdtBal = v
		}
	}
	fmt.Printf("saldo sebelum: USDC=%.6g USDT=%.6g\n", usdcBal, usdtBal)
	if usdcBal <= 0 {
		fmt.Println("tidak ada USDC untuk ditukar.")
		return
	}

	// Best bid USDC-USDT.
	sym := "USDC-USDT"
	bctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	book, berr := client.Orderbook.Get(bctx, sym, 0)
	cancel()
	if berr != nil || !book.Available || len(book.Bids) == 0 {
		log.Fatalf("orderbook %s tidak tersedia: %v", sym, berr)
	}
	bestBid := &book.Bids[0]
	for i := range book.Bids {
		if book.Bids[i].Price.Ticks() > bestBid.Price.Ticks() {
			bestBid = &book.Bids[i]
		}
	}
	bid, _ := strconv.ParseFloat(bestBid.Price.Format(), 64)
	if bid <= 0 {
		log.Fatalf("bid %s tidak valid", sym)
	}

	// Qty = 99.5% saldo USDC, dibulatkan ke BAWAH ke step size pair.
	// (Jual 100% ditolak exchange "Insufficient funds" — pola sama
	// seperti sellall: sisakan 0.5% untuk fee/pembulatan.)
	qty := usdcBal * 0.995
	decimals := 6
	if sc := client.Catalogs.QuantityScaleForAsset("USDC"); sc != nil {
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
	if q, _ := strconv.ParseFloat(qtyStr, 64); q <= 0 {
		log.Fatal("qty hasil format 0")
	}
	estUSDT := qty * bid
	fmt.Printf("rencana: jual %s USDC @bid %.6g -> ~%.4f USDT (fee taker ~0.09%%)\n", qtyStr, bid, estUSDT)
	if *dry {
		fmt.Println("[DRY] tidak ada order dipasang.")
		return
	}

	price := models.PriceFromDecimal(strconv.FormatFloat(bid, 'f', 10, 64))
	tif := "gtc"
	cid := fmt.Sprintf("slot-swapusdc-%d", time.Now().UnixNano())
	kctx, cancel2 := context.WithTimeout(ctx, 15*time.Second)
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
		log.Fatalf("pasang order jual USDC gagal: %v", oerr)
	}
	fmt.Printf("[OK] order jual USDC terkirim oid=%s qty=%s @%.6g\n", ores.OrderID, qtyStr, bid)

	// Tunggu isi, lalu baca ulang saldo untuk verifikasi.
	time.Sleep(5 * time.Second)
	balRes2, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("Balances.List (sesudah): %v", err)
	}
	var usdcAfter, usdtAfter float64
	for _, b := range balRes2.Balances {
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			continue
		}
		v, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if b.AssetID == *usdcID {
			usdcAfter = v
		}
		if b.AssetID == *usdtID {
			usdtAfter = v
		}
	}
	fmt.Printf("saldo sesudah: USDC=%.6g USDT=%.6g (USDT +%.4f)\n", usdcAfter, usdtAfter, usdtAfter-usdtBal)
}
