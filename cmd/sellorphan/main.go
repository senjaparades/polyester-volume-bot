package main

// cmd/sellorphan: jual posisi yatim (TRX + XAUT) SEKARANG untuk membebaskan dana.
// Langkah: (1) batalkan order sell yatim yang masih working di harga lama,
// (2) baca saldo Trading aktual, (3) jual ~99.5% saldo di best bid (limit
// marketable, postOnly=false) supaya langsung terisi.
// Dijalankan hanya atas perintah eksplisit DWI. TIDAK menampilkan secret.

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[\"'](.*)[\"']\s*$`)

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

func bestBid(ctx context.Context, c *polyester.Client, symbol string) (string, error) {
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	book, err := c.Orderbook.Get(kctx, symbol, 0)
	if err != nil {
		return "", err
	}
	if !book.Available || len(book.Bids) == 0 {
		return "", fmt.Errorf("orderbook %s belum siap", symbol)
	}
	var b *models.OrderbookLevel
	for i := range book.Bids {
		if b == nil || book.Bids[i].Price.Ticks() > b.Price.Ticks() {
			b = &book.Bids[i]
		}
	}
	return b.Price.Format(), nil
}

func tradingBalance(ctx context.Context, c *polyester.Client, assetID uint32) (float64, error) {
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Akun "main": Balances.List dengan UUID account ditolak
	// ("scoped to the root account"), seperti di orphancheck.
	list, err := c.Balances.List(kctx, "main", nil)
	if err != nil {
		return 0, err
	}
	for _, b := range list.Balances {
		if b.AssetID == assetID {
			s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
			if ferr != nil {
				return 0, ferr
			}
			return strconv.ParseFloat(s, 64)
		}
	}
	return 0, nil
}

func main() {
	sec := loadSecrets("../secrets.ps1")
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	keyID := sec["POLYESTER_API_KEY_ID"]
	privKey := sec["POLYESTER_API_PRIVATE_KEY"]
	if accountID == "" || keyID == "" || privKey == "" {
		log.Fatal("secrets.ps1 tidak lengkap")
	}
	client, err := polyester.New(polyester.Config{
		Environment:      &polyester.TestnetEnvironment,
		APIKeyID:         keyID,
		APIPrivateKey:    auth.NewSecret(privKey),
		DefaultAccountID: &accountID,
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}

	// Order sell yatim yang masih working (dari orphancheck 15:43 WIB).
	cancels := []struct{ oid, sym string }{
		{"jFkNnuvMbqX", "TRX-USDT"},
		{"CUeoqP8rrqA", "TRX-USDT"},
		{"RpnLozgMkm6", "XAUT-USDT"},
	}
	for _, cn := range cancels {
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_, err := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(cn.oid), &cn.sym, nil, nil)
		cancel()
		if err != nil {
			log.Printf("cancel %s (%s) gagal/terminal: %v", cn.oid, cn.sym, err)
		} else {
			log.Printf("cancel %s (%s) diterima", cn.oid, cn.sym)
		}
	}
	time.Sleep(3 * time.Second)

	// Jual saldo aktual di best bid (marketable limit).
	targets := []struct{ asset, sym string }{
		{"TRX", "TRX-USDT"},
		{"XAUT", "XAUT-USDT"},
	}
	for _, t := range targets {
		idp := client.Catalogs.LedgerIDForAsset(t.asset)
		if idp == nil {
			log.Printf("%s: asset tidak dikenal", t.asset)
			continue
		}
		bal, err := tradingBalance(ctx, client, *idp)
		if err != nil {
			log.Printf("%s: baca saldo gagal: %v", t.asset, err)
			continue
		}
		if bal <= 0 {
			log.Printf("%s: saldo 0, lewati", t.asset)
			continue
		}
		// Jual 99.5% (sisakan debu supaya tidak kena insufficient funds karena pembulatan).
		qty := bal * 0.995
		qty = math.Floor(qty*1e6) / 1e6
		if qty <= 0 {
			log.Printf("%s: qty terlalu kecil (%.6f), lewati", t.asset, qty)
			continue
		}
		bid, err := bestBid(ctx, client, t.sym)
		if err != nil {
			log.Printf("%s: baca bid gagal: %v", t.asset, err)
			continue
		}
		qtyStr := strconv.FormatFloat(qty, 'f', 6, 64)
		sym := t.sym
		tif := "gtc"
		price := models.PriceFromDecimal(bid)
		cid := fmt.Sprintf("sellorphan-%s-%d", strings.ToLower(t.asset), time.Now().UnixNano())
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := client.Orders.Create(kctx, models.CreateOrderRequest{
			Symbol:        &sym,
			Side:          "sell",
			OrderType:     "limit",
			TIF:           &tif,
			Qty:           models.QtyFromDecimal(qtyStr),
			Price:         &price,
			ClientOrderID: &cid,
		}, nil)
		cancel()
		if err != nil {
			log.Printf("JUAL %s GAGAL qty=%s @%s: %v", t.sym, qtyStr, bid, err)
			continue
		}
		log.Printf("JUAL %s terkirim: qty=%s @%s (best bid) oid=%s status=%s", t.sym, qtyStr, bid, res.OrderID, res.Status)
	}
}
