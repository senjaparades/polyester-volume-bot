package main

// cmd/cancelorder: batalkan satu order berdasarkan order ID (dipakai untuk
// order yatim yang slot-nya sudah menyerah). Verifikasi status akhir.
// Penggunaan: go run ./cmd/cancelorder <orderID> <symbol>
// Contoh: go run ./cmd/cancelorder bSH9u2P1he8 ZEC-USDT

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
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
		m := secretLine.FindStringSubmatch(strings.TrimSpace(sc.Text()))
		if m != nil {
			out[m[1]] = m[2]
		}
	}
	return out
}

func main() {
	if len(os.Args) != 3 {
		log.Fatalf("pakai: go run ./cmd/cancelorder <orderID> <symbol>")
	}
	orderID, symbol := os.Args[1], os.Args[2]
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
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}
	sym := symbol
	kctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := client.Orders.Cancel(kctx, nil, models.OrderKeyByID(orderID), &sym, nil, nil); err != nil {
		log.Fatalf("batal %s: %v", orderID, err)
	}
	// Verifikasi: baca status akhir.
	time.Sleep(2 * time.Second)
	gctx, gcancel := context.WithTimeout(ctx, 30*time.Second)
	defer gcancel()
	o, err := client.Orders.Get(gctx, nil, models.OrderKeyByID(orderID), nil, false, false)
	if err != nil {
		log.Fatalf("baca status %s: %v", orderID, err)
	}
	if o.Order == nil {
		log.Fatalf("order %s tidak ditemukan setelah batal", orderID)
	}
	cum, _ := o.Order.CumQty.Format()
	leaves, _ := o.Order.LeavesQty.Format()
	fmt.Printf("order %s (%s): status=%s terisi=%s sisa=%s\n", orderID, symbol, o.Order.Status, cum, leaves)
	if o.Order.Status != "canceled" {
		log.Fatalf("status akhir bukan canceled: %s", o.Order.Status)
	}
	fmt.Println("BATAL OK")
}
