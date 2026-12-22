package main

// assetmap: petakan asset_id -> simbol via LedgerIDForAsset untuk tiap simbol
// kandidat, supaya saldo Trading bisa dinilai dengan benar.
import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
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
	if err := client.WaitForFundingCatalog(ctx); err != nil {
		log.Printf("funding catalog: %v (lanjut tanpa itu)", err)
	}
	syms := []string{"USDT", "BTC", "ETH", "LTC", "SOL", "BONK", "POL", "DOGE", "XRP", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "SHIB", "WLD", "BCH", "ETC"}
	for _, s := range syms {
		id := client.Catalogs.LedgerIDForAsset(s)
		scale := client.Catalogs.QuantityScaleForAsset(s)
		scaleStr := "?"
		if scale != nil {
			scaleStr = fmt.Sprintf("%d", *scale)
		}
		if id != nil {
			fmt.Printf("asset_id=%-4d %-5s qtyScale=%s\n", *id, s, scaleStr)
		} else {
			fmt.Printf("asset_id=???  %-5s qtyScale=%s (tidak ketemu)\n", s, scaleStr)
		}
	}
}
