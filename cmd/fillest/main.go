package main

// cmd/fillest: tes fill di testnet. Membeli limit di best ask (langsung kena),
// membaca status dan CumQty dari Orders.Get, lalu menjual kembali di best bid.
//
// Jalankan dari D:\polyester-slot-bot:
//   . .\keys.ps1
//   $env:ORDER_TEST_CONFIRM="YES"
//   go run ./cmd/fillest
//
// Belum terverifikasi: signature Orders.Get (dipakai sama dengan bot lama).
// Kalau tidak cocok, pesan compile akan menunjukkan baris yang salah.

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func topOfBook(ctx context.Context, c *polyester.Client, symbol string) (bid, ask string, err error) {
	kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	book, err := c.Orderbook.Get(kctx, symbol, 0)
	if err != nil {
		return "", "", err
	}
	if !book.Available || len(book.Bids) == 0 || len(book.Asks) == 0 {
		return "", "", fmt.Errorf("orderbook %s belum siap", symbol)
	}
	var b, a *models.OrderbookLevel
	for i := range book.Bids {
		if b == nil || book.Bids[i].Price.Ticks() > b.Price.Ticks() {
			b = &book.Bids[i]
		}
	}
	for i := range book.Asks {
		if a == nil || book.Asks[i].Price.Ticks() < a.Price.Ticks() {
			a = &book.Asks[i]
		}
	}
	return b.Price.Format(), a.Price.Format(), nil
}

// place membuat order limit dengan client order ID. postOnly=false agar langsung kena.
func place(ctx context.Context, c *polyester.Client, symbol, side, qty, px, cid string) error {
	sym := symbol
	tif := "gtc"
	price := models.PriceFromDecimal(px)
	kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := c.Orders.Create(kctx, models.CreateOrderRequest{
		Symbol:        &sym,
		Side:          side,
		OrderType:     "limit",
		TIF:           &tif,
		Qty:           models.QtyFromDecimal(qty),
		Price:         &price,
		ClientOrderID: &cid,
	}, nil)
	if err != nil {
		return fmt.Errorf("create %s: %w", side, err)
	}
	log.Printf("create %s diterima: oid=%s status=%s", side, res.OrderID, res.Status)
	return nil
}

// waitStatus membaca status order sampai terminal atau batas waktu, lalu mencetak CumQty.
func waitStatus(ctx context.Context, c *polyester.Client, symbol, cid string, maxWait time.Duration) {
	deadline := time.Now().Add(maxWait)
	for {
		gctx, gcancel := context.WithTimeout(ctx, 5*time.Second)
		d, err := c.Orders.Get(gctx, nil, models.OrderKeyByClientID(cid), nil, false, false)
		gcancel()
		if err != nil {
			log.Printf("get %s: %v", cid, err)
		} else {
			o := d.Order
			cum, _ := o.CumQty.Format()
			log.Printf("[%s] status=%q cum_qty=%s avg_px=%s terminal_ts=%q", symbol, o.Status, cum, o.AvgPrice(), o.TerminalTsNs)
			if o.TerminalTsNs != "" {
				return
			}
		}
		if time.Now().After(deadline) {
			log.Printf("[%s] belum terminal setelah %v", symbol, maxWait)
			return
		}
		time.Sleep(time.Second)
	}
}

func main() {
	for _, k := range []string{"POLYESTER_ACCOUNT_ID", "POLYESTER_API_KEY_ID", "POLYESTER_API_PRIVATE_KEY"} {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			log.Fatalf("%s belum diisi. Jalankan . .\\keys.ps1 dulu", k)
		}
	}
	if os.Getenv("ORDER_TEST_CONFIRM") != "YES" {
		log.Fatal("tes ini mengirim order sungguhan ke testnet. Isi ORDER_TEST_CONFIRM=YES.")
	}

	symbol := envOr("TEST_SYMBOL", "BTC-USDT")
	qty := envOr("TEST_QTY", "0.001")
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

	bid, ask, err := topOfBook(ctx, client, symbol)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("best bid %s, best ask %s", bid, ask)

	// 1. Beli langsung kena di ask.
	buyCID := fmt.Sprintf("fill-buy-%d", time.Now().UnixNano())
	if err := place(ctx, client, symbol, "buy", qty, ask, buyCID); err != nil {
		log.Fatal(err)
	}
	waitStatus(ctx, client, symbol, buyCID, 20*time.Second)

	// 2. Jual kembali langsung kena di bid, supaya posisi kembali flat.
	bid2, _, err := topOfBook(ctx, client, symbol)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := strconv.ParseFloat(bid2, 64); err != nil {
		log.Fatalf("harga bid tidak valid: %q", bid2)
	}
	sellCID := fmt.Sprintf("fill-sell-%d", time.Now().UnixNano())
	if err := place(ctx, client, symbol, "sell", qty, bid2, sellCID); err != nil {
		log.Fatal(err)
	}
	waitStatus(ctx, client, symbol, sellCID, 20*time.Second)
	log.Println("tes fill selesai. Cek di aplikasi Polyester: dua order harus terisi dan posisi kembali flat.")
}
