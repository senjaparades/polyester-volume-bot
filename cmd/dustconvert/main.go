package main

// cmd/dustconvert: konversi debu (saldo Trading terlalu kecil untuk order)
// menjadi USDT via DustConversionsService.
// Alur: ListBalances (preview) -> Quote (30 detik) -> Convert -> poll Get.
// Idempotency key unik per jalan supaya retry tidak dobel konversi.
// TIDAK menampilkan secret.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/dustconvert
//
// Butuh scope CONVERT_DUST pada API key (Quote/Convert) dan READ_BALANCES
// (ListBalances). Kalau scope tidak ada, error-nya dilaporkan.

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

	// 1. Preview debu yang memenuhi syarat -> USDT.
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
	if eligible == 0 {
		fmt.Println("tidak ada debu yang memenuhi syarat untuk dikonversi.")
		return
	}

	// 2. Quote (berlaku 30 detik).
	q, err := client.DustConversions.Quote(ctx, usdt, nil, nil)
	if err != nil {
		log.Fatalf("Quote: %v", err)
	}
	if q.QuoteID == "" {
		fmt.Println("quote kosong (tidak ada payout) — batal.")
		return
	}
	fmt.Printf("quote: id=%s payout=%s USDT gross=%s USD (fee %d bps)\n",
		q.QuoteID, fmtAmt(q.Payout), fmtAmt(q.GrossUSD), q.FeeBps)

	// 3. Convert (idempotent).
	idem := fmt.Sprintf("dust-%d", time.Now().UnixNano())
	conv, err := client.DustConversions.Convert(ctx, q.QuoteID, idem, nil, nil)
	if err != nil {
		log.Printf("Convert gagal: %v", err)
		log.Printf("Convert gagal (detail): %#v", err)
		os.Exit(1)
	}
	fmt.Printf("konversi: id=%s state=%s\n", conv.ConversionID, conv.State)

	// 4. Kalau masih processing, poll sampai selesai (maks 60 detik).
	for i := 0; i < 12 && conv.State == "processing"; i++ {
		time.Sleep(5 * time.Second)
		conv, err = client.DustConversions.Get(ctx, conv.ConversionID, nil, nil)
		if err != nil {
			log.Fatalf("Get konversi: %v", err)
		}
		fmt.Printf("  poll: state=%s\n", conv.State)
	}
	fmt.Printf("HASIL: state=%s", conv.State)
	if conv.RefusalCode != "" {
		fmt.Printf(" refusal=%s", conv.RefusalCode)
	}
	fmt.Printf(" payout=%s USDT fee=%s (fee %d bps)\n", fmtAmt(conv.Payout), fmtAmt(conv.Fee), conv.FeeBps)
	for _, s := range conv.Sources {
		fmt.Printf("  sumber: %-10s amount=%s\n", assetName(s.AssetID), fmtAmt(s.Amount))
	}
}
