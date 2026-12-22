package main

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
	for _, sym := range []string{"LTC-USDT", "HYPE-USDT", "BTC-USDT", "ETH-USDT", "XRP-USDT", "SOL-USDT", "BONK-USDT"} {
		pc, ok := client.Catalogs.PairConstraintsForSymbol(sym)
		if !ok {
			fmt.Printf("%-10s constraints tidak ketemu\n", sym)
			continue
		}
		fmt.Printf("%-10s step=%s (scaled %d) minQty=%s baseScale=%d\n", sym, pc.StepSize, pc.StepSizeScaled, pc.MinQtyBase, pc.BaseQuantityScale)
	}
}
