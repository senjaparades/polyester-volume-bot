package main

// cmd/vipcheck: baca katalog tier VIP + status VIP akun + fee efektif (read-only).
// Memakai kredensial yang sama seperti bot (dari secrets.ps1) tapi HANYA
// untuk membaca — tidak mengirim order, tidak menampilkan secret.
//
// Jalankan dari direktori polyester-slot-bot:
//   go run ./cmd/vipcheck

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
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*["'](.*)["']\s*$`)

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

func strptr(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

func main() {
	// Cari secrets.ps1: di samping direktori proyek (../secrets.ps1).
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

	// 1. Katalog tier (publik).
	tiers, err := client.VIP.ListVIPTiers(ctx)
	if err != nil {
		log.Fatalf("ListVIPTiers: %v", err)
	}
	fmt.Printf("=== KATALOG VIP (policy v%d, retention %d bps) ===\n", tiers.PolicyVersion, tiers.RetentionThresholdBp)
	fmt.Printf("%-6s %-18s %-18s %-10s %-10s\n", "TIER", "VOLUME_30D_USD", "EQUITY_AOP_USD", "MAKER%", "TAKER%")
	for _, t := range tiers.Tiers {
		fmt.Printf("%-6d %-18s %-18s %-10s %-10s\n", t.Tier, t.VolumeThresholdUsd, strptr(t.AopThresholdUsd), t.MakerFeeRatePercent, t.TakerFeeRatePercent)
	}

	// 2. Status akun (butuh izin READ_VIP_STATUS di API key).
	fmt.Println()
	st, err := client.VIP.GetVIPStatus(ctx)
	if err != nil {
		fmt.Printf("GetVIPStatus gagal: %v\n", err)
		fmt.Println("(API key mungkin tidak punya izin READ_VIP_STATUS; cek di aplikasi Polyester.)")
	} else {
		fmt.Println("=== STATUS VIP AKUN ===")
		fmt.Printf("Tier efektif : VIP %d (volume: VIP %d, equity: VIP %d)\n", st.Tier, st.VolumeTier, st.AopTier)
		fmt.Printf("Volume 30 hari : %s USD\n", strptr(st.SettledVolume30DUsd))
		fmt.Printf("Equity rata2 30 hari : %s USD\n", strptr(st.AverageAop30DUsd))
		if st.NextTierThresholds != nil {
			fmt.Printf("Tier berikut : VIP %d — butuh volume %s USD ATAU equity %s USD\n",
				st.NextTierThresholds.Tier, st.NextTierThresholds.VolumeThresholdUsd, st.NextTierThresholds.AopThresholdUsd)
		}
		if st.EvaluatedAt != nil {
			fmt.Printf("Dievaluasi : %s\n", st.EvaluatedAt.Format("2006-01-02 15:04:05"))
		}
	}

	// 3. Fee efektif akun (maker/taker riil + tier yang dipakai).
	fmt.Println()
	rates, err := client.Fees.GetSpotFeeRates(ctx, nil, nil, nil)
	if err != nil {
		fmt.Printf("GetSpotFeeRates gagal: %v\n", err)
		return
	}
	fmt.Println("=== FEE EFEKTIF AKUN (per symbol, 5 pertama) ===")
	n := 0
	for _, r := range rates.FeeRates {
		fmt.Printf("%-12s VIP %d  maker %s%%  taker %s%%  (reserve post-only %s%%)\n",
			r.Symbol, r.VIPTier, r.MakerFeeRatePercent, r.TakerFeeRatePercent, r.PostOnlyReserveFeeRatePercent)
		n++
		if n >= 5 {
			break
		}
	}
	fmt.Printf("(total %d symbol)\n", len(rates.FeeRates))
}
