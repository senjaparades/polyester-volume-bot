package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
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
	// Jual pasar qty TEPAT posisi lama (bukan seluruh saldo — posisi baru
	// punya sell sendiri dan tidak boleh ikut terjual).
	targets := []struct{ sym, qty string }{
		{"BTC-USDT", "0.008151"},
		{"TRX-USDT", "1948.945119"},
	}
	for _, t := range targets {
		bctx, bcancel := context.WithTimeout(ctx, 5*time.Second)
		book, berr := client.Orderbook.Get(bctx, t.sym, 0)
		bcancel()
		if berr != nil || !book.Available || len(book.Bids) == 0 {
			log.Printf("[%s] baca book gagal: %v", t.sym, berr)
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
		cid := fmt.Sprintf("sellold-%d", time.Now().UnixNano())
		sym := t.sym
		kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, merr := client.Orders.Create(kctx, models.CreateOrderRequest{
			Symbol:        &sym,
			Side:          "sell",
			OrderType:     "limit",
			TIF:           &tif,
			Qty:           models.QtyFromDecimal(t.qty),
			Price:         &price,
			PostOnly:      false,
			ClientOrderID: &cid,
		}, nil)
		cancel()
		if merr != nil {
			log.Printf("[%s] jual pasar gagal: %v", t.sym, merr)
			continue
		}
		log.Printf("[%s] jual pasar terkirim qty=%s @%s oid=%s", t.sym, t.qty, bestBid, res.OrderID)
		_ = strings.TrimSpace
	}
}
