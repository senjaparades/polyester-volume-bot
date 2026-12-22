package main

// cmd/orphancheck: baca saldo Trading semua aset + order terbuka (read-only).
// Untuk memeriksa posisi yatim (aset yang bot beli tapi gagal jual) dan order
// terbuka yang tidak dilacak bot setelah restart. TIDAK mengirim order,
// TIDAK membatalkan apa pun, TIDAK menampilkan secret.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/orphancheck

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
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
	sec := loadSecrets("../secrets.ps1")
	accountID := sec["POLYESTER_ACCOUNT_ID"]
	keyID := sec["POLYESTER_API_KEY_ID"]
	privKey := sec["POLYESTER_API_PRIVATE_KEY"]
	if accountID == "" || keyID == "" || privKey == "" {
		log.Fatal("secrets.ps1 tidak lengkap (butuh ACCOUNT_ID, API_KEY_ID, API_PRIVATE_KEY)")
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

	// Nama aset untuk asset_id, dari katalog.
	knownAssets := []string{"USDT", "BTC", "ETH", "LTC", "SOL", "BONK", "DOGE", "XRP", "POL", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH"}
	assetName := map[uint32]string{}
	for _, a := range knownAssets {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil {
			assetName[*id] = a
		}
	}

	fmt.Println("=== SALDO TRADING (bukan nol) ===")
	res, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("Balances.List: %v", err)
	}
	for _, b := range res.Balances {
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			s = "?"
		}
		if s == "0" || s == "0.000000000000000000" || s == "?" {
			continue
		}
		name := assetName[b.AssetID]
		if name == "" {
			name = fmt.Sprintf("asset_id=%d", b.AssetID)
		}
		fmt.Printf("%-6s trading=%s\n", name, s)
	}

	fmt.Println()
	fmt.Println("=== ORDER TERBUKA ===")
	orders, err := client.Orders.ListOpen(ctx, nil, nil, nil, nil, false, false, nil)
	if err != nil {
		log.Fatalf("Orders.ListOpen: %v", err)
	}
	if len(orders.Orders) == 0 {
		fmt.Println("(tidak ada order terbuka)")
	}
	for _, o := range orders.Orders {
		sym := ""
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sym = *s
		} else {
			sym = fmt.Sprintf("symbol_id=%d", o.SymbolID)
		}
		qty, _ := o.LeavesQty.Format()
		px := o.Price.Format()
		fmt.Printf("%-12s %-4s %-10s leaves=%s harga=%s oid=%s client=%s\n",
			sym, o.Side, o.Status, qty, px, o.OrderID, o.ClientOrderID)
	}
}
