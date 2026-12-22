package main

// cmd/dustpreview: PREVIEW ONLY (read-only) — daftar debu (saldo Trading
// terlalu kecil untuk order) yang memenuhi syarat konversi ke USDT.
// TANPA Quote, TANPA Convert — tidak memindahkan dana.
// Butuh scope READ_BALANCES pada API key. TIDAK menampilkan secret.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/dustpreview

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
	"github.com/Fabric-Labs/polyester-sdk-go/models"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[\"'](.*)[\"']\s*$`)

var assetNames = map[uint32]string{
	1: "USDT", 2: "USDC", 3: "BTC", 4: "SOL", 5: "BNB", 6: "ETH",
	7: "BONK", 17: "XRP", 18: "LTC", 19: "DOGE", 20: "BCH", 22: "AVAX", 23: "HYPE", 24: "POL",
	25: "TRX", 26: "ETC", 40: "XAUT", 41: "SHIB", 42: "ARB", 43: "ZEC", 44: "WLD",
}

func assetName(id uint32) string {
	if n, ok := assetNames[id]; ok {
		return n
	}
	return fmt.Sprintf("asset_id=%d", id)
}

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

func fmtAmt(a models.AssetAmountScaled) string {
	s, err := a.Format()
	if err != nil {
		return "?"
	}
	return s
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
	ctx := context.Background()
	const usdt = 1

	bal, err := client.DustConversions.ListBalances(ctx, usdt, nil, nil)
	if err != nil {
		log.Fatalf("ListBalances: %v", err)
	}
	fmt.Printf("target: USDT (fee %d bps), payout kira-kira %s USDT, gross %s USD\n",
		bal.FeeBps, fmtAmt(bal.Payout), fmtAmt(bal.GrossUSD))
	eligible := 0
	for _, b := range bal.Balances {
		usd := "?"
		if b.USDValue != nil {
			usd = fmtAmt(*b.USDValue)
		}
		fmt.Printf("  %-10s amount=%s usd=%s eligibility=%s\n",
			assetName(b.AssetID), fmtAmt(b.Amount), usd, b.Eligibility)
		if b.Eligibility == "eligible" {
			eligible++
		}
	}
	fmt.Printf("eligible: %d dari %d saldo\n", eligible, len(bal.Balances))
	fmt.Println("PREVIEW ONLY — tidak ada konversi yang dilakukan.")
}
