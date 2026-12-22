// pnltrack: pantau PnL PolySlot dari log (read-only, tanpa restart bot).
// API PnL resmi butuh READ_PNL yang TIDAK dimiliki key bot, jadi PnL dihitung
// dari fill di bot.log (FIFO per symbol) + harga live untuk posisi terbuka.
//   Realized = (sellPx - buyPx) * qty - fee maker 4bps x (notional beli+jual)
//   Unrealized = (bestBid sekarang - buyPx) * qty posisi terbuka
//   Equity = USDT + saldo kripto x harga live; PnL total vs baseline.
// Baseline: ekuitas saat bot restart 18:27 WIB 3 Des 2026 (USDT 2477.15 +
// debu ~9.30 = ~2486.45). Angka log hanya mencakup isi bot.log saat ini.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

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

type lot struct {
	qty   float64
	price float64
}

var (
	buyRe        = regexp.MustCompile(`\[([A-Z]+-USDT)\] buy terisi ([\d.]+) @([\d.]+)`)
	sellRe       = regexp.MustCompile(`\[([A-Z]+-USDT)\] sell terisi ([\d.]+) @([\d.]+)`)
	sellMarketRe = regexp.MustCompile(`\[([A-Z]+-USDT)\] sell market terisi ([\d.]+) @([\d.]+)`)
)

const makerFeeBps = 4.0 // VIP 4 maker 0.04%
const takerFeeBps = 9.0 // VIP 4 taker 0.09% (jual pasar / stop-loss)

// pnlSince: hanya fill sejak waktu ini yang dihitung (sesi berjalan).
// Default = restart bot 18:27 WIB 3 Des 2026 (11:27:49 UTC). Bisa diubah
// lewat env PNL_SINCE ("2026/12/03 11:27:49"). Fill sebelum waktu ini
// (termasuk sellall/cleansell yang tidak tercatat di bot.log) dikecualikan
// supaya realized tidak tercampur trade strategi lama.
func pnlSince() time.Time {
	v := os.Getenv("PNL_SINCE")
	if v == "" {
		v = "2026/12/03 11:27:49"
	}
	t, err := time.Parse("2006/01/02 15:04:05", v)
	if err != nil {
		return time.Time{}
	}
	return t
}

var tsRe = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2})`)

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

	// --- 1. Baca fill dari bot.log, cocokkan FIFO per symbol ---
	logPath := "../bot.log"
	if len(os.Args) > 1 {
		logPath = os.Args[1]
	}
	open := map[string][]lot{}
	realized := 0.0
	fees := 0.0
	vol := 0.0
	cycles := 0
	// matchSell: cocokkan satu fill jual (limit/market) ke lot FIFO.
	// sellFeeBps = fee sisi jual (maker 4 bps untuk sell limit,
	// taker 9 bps untuk jual pasar); sisi beli selalu maker.
	matchSell := func(sym string, q, p, sellFeeBps float64) {
		vol += q * p
		remain := q
		for remain > 1e-12 && len(open[sym]) > 0 {
			l := open[sym][0]
			take := math.Min(remain, l.qty)
			gross := (p - l.price) * take
			fee := (makerFeeBps*l.price*take + sellFeeBps*p*take) / 10000
			realized += gross - fee
			fees += fee
			remain -= take
			l.qty -= take
			if l.qty <= 1e-12 {
				open[sym] = open[sym][1:]
			} else {
				open[sym][0] = l
			}
		}
		cycles++
	}
	f, err := os.Open(logPath)
	if err != nil {
		log.Fatalf("buka log: %v", err)
	}
	since := pnlSince()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		// Lewati fill sebelum sesi berjalan.
		if tm := tsRe.FindStringSubmatch(line); tm != nil {
			if t, err := time.Parse("2006/01/02 15:04:05", tm[1]); err == nil && t.Before(since) {
				continue
			}
		}
		if m := buyRe.FindStringSubmatch(line); m != nil {
			q, _ := strconv.ParseFloat(m[2], 64)
			p, _ := strconv.ParseFloat(m[3], 64)
			open[m[1]] = append(open[m[1]], lot{qty: q, price: p})
			vol += q * p
			continue
		}
		if m := sellRe.FindStringSubmatch(line); m != nil {
			q, _ := strconv.ParseFloat(m[2], 64)
			p, _ := strconv.ParseFloat(m[3], 64)
			matchSell(m[1], q, p, makerFeeBps)
			continue
		}
		if m := sellMarketRe.FindStringSubmatch(line); m != nil {
			q, _ := strconv.ParseFloat(m[2], 64)
			p, _ := strconv.ParseFloat(m[3], 64)
			matchSell(m[1], q, p, takerFeeBps)
		}
	}
	f.Close()

	// --- 2. Harga live (best bid) + saldo untuk unrealized & equity ---
	bal, err := client.Balances.List(ctx, "main", nil)
	if err != nil {
		log.Fatalf("baca saldo: %v", err)
	}
	// Harga live per symbol dari overview (LastPrice) — cukup untuk valuasi.
	ov, err := client.MarketOverview.List(ctx, nil, 200, "", false, "")
	if err != nil {
		log.Fatalf("baca overview: %v", err)
	}
	price := map[string]float64{}
	for _, m := range ov.Markets {
		if v, e := strconv.ParseFloat(m.LastPrice.Format(), 64); e == nil && v > 0 {
			price[m.Symbol] = v
		}
	}
	usdt := 0.0
	equity := 0.0
	unrealized := 0.0
	openVal := 0.0
	// Saldo per aset (pakai asset map yang sama dengan orphancheck: id->simbol).
	assetSym := map[uint32]string{1: "USDT", 2: "USDC", 3: "BTC", 4: "SOL", 5: "BNB", 6: "ETH", 7: "BONK", 17: "XRP", 18: "LTC", 19: "DOGE", 20: "BCH", 22: "AVAX", 23: "HYPE", 24: "POL", 25: "TRX", 26: "ETC", 40: "XAUT", 41: "SHIB", 42: "ARB", 43: "ZEC", 44: "WLD"}
	for _, b := range bal.Balances {
		sym, ok := assetSym[b.AssetID]
		if !ok {
			continue
		}
		amtStr, ferr := codecs.FormatLedgerU128(b.Trading, codecs.LedgerScale)
		if ferr != nil {
			continue
		}
		amt, _ := strconv.ParseFloat(amtStr, 64)
		if sym == "USDT" {
			usdt = amt
			equity += amt
			continue
		}
		px, ok := price[sym+"-USDT"]
		if !ok || amt <= 0 {
			continue
		}
		equity += amt * px
	}
	// Unrealized dari lot terbuka (FIFO) dinilai di best bid ~ LastPrice.
	for sym, lots := range open {
		px, ok := price[sym]
		if !ok {
			continue
		}
		for _, l := range lots {
			unrealized += (px - l.price) * l.qty
			openVal += l.qty * px
		}
	}

	const baseline = 2486.45 // ekuitas saat restart 18:27 WIB 3 Des 2026
	total := realized + unrealized
	fmt.Printf("=== PnL PolySlot (sesi sejak %s, %s) ===\n", since.Format("2006-01-02 15:04 UTC"), time.Now().Format("2006-01-02 15:04 WIB"))
	fmt.Printf("Realized (siklus selesai) : %+.2f USD (%d sell)\n", realized, cycles)
	fmt.Printf("Unrealized (posisi buka)  : %+.2f USD (nilai posisi %.2f)\n", unrealized, openVal)
	fmt.Printf("Fee maker (4+4 bps)      : %.2f USD\n", fees)
	fmt.Printf("Volume (log)              : %.2f USD\n", vol)
	fmt.Printf("PnL total                 : %+.2f USD\n", total)
	fmt.Printf("Equity sekarang           : %.2f USD (USDT %.2f)\n", equity, usdt)
	fmt.Printf("PnL vs baseline %.2f     : %+.2f USD\n", baseline, equity-baseline)
	// Per symbol posisi terbuka
	syms := []string{}
	for s := range open {
		if len(open[s]) > 0 {
			syms = append(syms, s)
		}
	}
	sort.Strings(syms)
	if len(syms) > 0 {
		fmt.Println("Posisi terbuka:")
		for _, s := range syms {
			q := 0.0
			cost := 0.0
			for _, l := range open[s] {
				q += l.qty
				cost += l.qty * l.price
			}
			avg := 0.0
			if q > 0 {
				avg = cost / q
			}
			px := price[s]
			fmt.Printf("  %-10s qty=%.6g avg=%.6g live=%.6g unrl=%+.2f\n", s, q, avg, px, (px-avg)*q)
		}
	}
}
