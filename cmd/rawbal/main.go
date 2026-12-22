package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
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
		log.Printf("funding: %v", err)
	}
	knownAssets := []string{"USDT", "BTC", "ETH", "LTC", "SOL", "BONK", "DOGE", "XRP", "POL", "HYPE", "TRX", "XAUT", "ZEC", "BNB", "USDC", "AVAX", "ARB", "ETC", "BCH"}
	assetName := map[uint32]string{}
	for _, a := range knownAssets {
		if id := client.Catalogs.LedgerIDForAsset(a); id != nil {
			assetName[*id] = a
		}
	}
	res, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatal(err)
	}
	for _, b := range res.Balances {
		s, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			s = "ERR:" + ferr.Error()
		}
		name := assetName[b.AssetID]
		if name == "" {
			name = fmt.Sprintf("id=%d", b.AssetID)
		}
		fmt.Printf("%-5s raw=%-32s display=%s\n", name, b.Trading, s)
	}
}
