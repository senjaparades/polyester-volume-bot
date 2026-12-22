package main

// cmd/cancelcheck: tes batal order post-only yang tidak terisi, di testnet.
//
// Alur:
//   1. ambil best bid
//   2. pasang beli post-only di 90% dari bid (tidak akan terisi)
//   3. tunggu 3 detik, lalu batalkan dengan client order ID
//   4. baca status akhir: harus "canceled" dan cum_qty harus 0
//
// Jalankan dari D:\polyester-slot-bot:
//   . .\keys.ps1
//   $env:ORDER_TEST_CONFIRM="YES"
//   go run ./cmd/cancelcheck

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

func main() {
	for _, k := range []string{"POLYESTER_ACCOUNT_ID", "POLYESTER_API_KEY_ID", "POLYESTER_API_PRIVATE_KEY"} {
		if strings.TrimSpace(os.Getenv(k)) == "" {
			log.Fatalf("%s belum diisi. Jalankan . .\\keys.ps1 dulu", k)
		}
	}
	if os.Getenv("ORDER_TEST_CONFIRM") != "YES" {
		log.Fatal("tes ini mengirim order sungguhan ke testnet. Isi ORDER_TEST_CONFIRM=YES.")
	}

	symbol := "BTC-USDT"
	qty := "0.001"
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

	// 1. Best bid.
	bctx, bcancel := context.WithTimeout(ctx, 5*time.Second)
	book, err := client.Orderbook.Get(bctx, symbol, 0)
	bcancel()
	if err != nil {
		log.Fatal(err)
	}
	if !book.Available || len(book.Bids) == 0 {
		log.Fatal("orderbook belum siap")
	}
	var best *models.OrderbookLevel
	for i := range book.Bids {
		if best == nil || book.Bids[i].Price.Ticks() > best.Price.Ticks() {
			best = &book.Bids[i]
		}
	}
	bidF, err := strconv.ParseFloat(best.Price.Format(), 64)
	if err != nil {
		log.Fatalf("harga bid tidak bisa dibaca: %v", err)
	}

	// 2. Beli post-only jauh di bawah bid.
	px := fmt.Sprintf("%.2f", bidF*0.9)
	cid := fmt.Sprintf("cancelcheck-%d", time.Now().UnixNano())
	sym := symbol
	tif := "gtc"
	price := models.PriceFromDecimal(px)
	cctx, ccancel := context.WithTimeout(ctx, 10*time.Second)
	res, err := client.Orders.Create(cctx, models.CreateOrderRequest{
		Symbol:        &sym,
		Side:          "buy",
		OrderType:     "limit",
		TIF:           &tif,
		Qty:           models.QtyFromDecimal(qty),
		Price:         &price,
		PostOnly:      true,
		ClientOrderID: &cid,
	}, nil)
	ccancel()
	if err != nil {
		log.Fatalf("create gagal: %v", err)
	}
	log.Printf("create diterima: oid=%s harga=%s (90%% dari bid %.2f)", res.OrderID, px, bidF)

	// 3. Tunggu sebentar, lalu batalkan.
	time.Sleep(3 * time.Second)
	kctx, kcancel := context.WithTimeout(ctx, 10*time.Second)
	_, err = client.Orders.Cancel(kctx, nil, models.OrderKeyByClientID(cid), &sym, nil, nil)
	kcancel()
	if err != nil {
		log.Fatalf("cancel gagal: %v (ORDER_ALREADY_TERMINAL berarti order sudah berakhir)", err)
	}
	log.Println("cancel diterima, menunggu status akhir")

	// 4. Baca status akhir.
	deadline := time.Now().Add(20 * time.Second)
	for {
		gctx, gcancel := context.WithTimeout(ctx, 5*time.Second)
		d, err := client.Orders.Get(gctx, nil, models.OrderKeyByClientID(cid), nil, false, false)
		gcancel()
		if err == nil {
			o := d.Order
			cum, _ := o.CumQty.Format()
			log.Printf("status=%q cum_qty=%s terminal_ts=%q", o.Status, cum, o.TerminalTsNs)
			if o.TerminalTsNs != "" {
				if o.Status == "canceled" && (cum == "0" || cum == "0.0" || cum == "") {
					log.Println("HASIL: OK. Order batal, tidak ada isi.")
				} else {
					log.Printf("HASIL: perlu dicek. status=%q cum_qty=%s", o.Status, cum)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			log.Fatal("status akhir belum muncul dalam 20 detik. Cek aplikasi secara manual.")
		}
		time.Sleep(time.Second)
	}
}
