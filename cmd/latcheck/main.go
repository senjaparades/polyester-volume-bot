package main

// latcheck: ukur latensi tiap jenis panggilan API Polyester (testnet).
// Membandingkan Orders.Get (baca status order) vs Orderbook.Get vs Balances.List
// vs MarketData.GetCandles — untuk cari tahu kenapa cuma Orders.Get yang timeout.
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
	// Ambil satu order terbuka untuk diuji Orders.Get.
	orders, err := client.Orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Fatalf("ListOpen: %v", err)
	}
	var testCID, testOID string
	if len(orders.Orders) > 0 {
		testCID = orders.Orders[0].ClientOrderID
		testOID = orders.Orders[0].OrderID
	}
	fmt.Printf("order uji: cid=%s oid=%s\n", testCID, testOID)
	timeit := func(name string, fn func(context.Context) error) {
		for i := 0; i < 3; i++ {
			kctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			t0 := time.Now()
			err := fn(kctx)
			dt := time.Since(t0)
			cancel()
			fmt.Printf("%-22s #%d: %8.0f ms  err=%v\n", name, i+1, float64(dt.Microseconds())/1000, err)
		}
	}
	timeit("Orderbook.Get LTC", func(kctx context.Context) error {
		_, err := client.Orderbook.Get(kctx, "LTC-USDT", 0)
		return err
	})
	timeit("Balances.List", func(kctx context.Context) error {
		_, err := client.Balances.List(kctx, "main", nil)
		return err
	})
	timeit("MarketData.Candles 5m", func(kctx context.Context) error {
		sym := "LTC-USDT"
		_, err := client.MarketData.GetCandles(kctx, &sym, nil, "5m", 3, nil, nil, true)
		return err
	})
	timeit("Orders.ListOpen", func(kctx context.Context) error {
		_, err := client.Orders.ListOpen(kctx, nil, nil, nil, nil, false, false, nil)
		return err
	})
	if testCID != "" {
		timeit("Orders.Get byClientID", func(kctx context.Context) error {
			_, err := client.Orders.Get(kctx, nil, models.OrderKeyByClientID(testCID), nil, false, false)
			return err
		})
	}
	if testOID != "" {
		timeit("Orders.Get byID", func(kctx context.Context) error {
			_, err := client.Orders.Get(kctx, nil, models.OrderKeyByID(testOID), nil, false, false)
			return err
		})
	}
}
