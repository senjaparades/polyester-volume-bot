package main

// cmd/fillvolume: hitung volume harian dari fill yang sudah settled via
// Trades.List (GetUserTrades), didedup berdasarkan (symbol_id, match_id).
//
// Pengganti volume-track.sh yang parse bot.log — log rapuh: baris OCO tidak
// ada harga, sebagian sell tidak ada @price, dan log bisa terpotong/rotate.
// Fill dari API adalah sumber kebenaran: harga + qty aktual per fill.
//
//   go run ./cmd/fillvolume -date 2026-12-10   # volume tanggal 10 Des (WIB)
//   go run ./cmd/fillvolume                    # hari ini (WIB)
//
// Window tanggal WIB [00:00, 24:00) = [kemarin 17:00 UTC, hari ini 17:00 UTC).
// Output meniru volume-track.sh (volume beli/jual/total + progres VIP)
// supaya mudah dibandingkan. Read-only: tidak ada order, tidak ada dana
// yang bergerak. Tidak mencetak secret.

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"math/big"
	"os"
	"regexp"
	"sort"
	"strconv"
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

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, k := range []string{"deadline_exceeded", "timeout", "timed out", "connection reset", "temporarily unavailable", "eof", "service is starting"} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

func parseRat(s string) (*big.Rat, error) {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return nil, fmt.Errorf("angka tidak valid: %q", s)
	}
	return r, nil
}

func fmtUSD(r *big.Rat) string {
	if r == nil {
		return "0.00"
	}
	return r.FloatString(2)
}

type symbolVolume struct {
	buy, sell *big.Rat
	buyN, sellN int
}

func newSymbolVolume() *symbolVolume {
	return &symbolVolume{buy: big.NewRat(0, 1), sell: big.NewRat(0, 1)}
}

// aggregate menjumlahkan volume dari daftar trade, didedup berdasarkan
// (symbol_id, match_id). Mengembalikan per-simbol, total beli, total jual,
// jumlah fill unik, dan jumlah duplikat yang dibuang.
func aggregate(trades []models.UserTrade) (map[uint32]*symbolVolume, *big.Rat, *big.Rat, int, int) {
	perSymbol := map[uint32]*symbolVolume{}
	seen := map[string]bool{}
	totalBuy := big.NewRat(0, 1)
	totalSell := big.NewRat(0, 1)
	unique, dups := 0, 0
	for _, tr := range trades {
		key := fmt.Sprintf("%d:%s", tr.SymbolID, tr.MatchID)
		if seen[key] {
			dups++
			continue
		}
		seen[key] = true
		unique++
		price, err := parseRat(tr.Price.Format())
		if err != nil {
			continue
		}
		qtyS, err := tr.Qty.Format()
		if err != nil {
			continue
		}
		qty, err := parseRat(qtyS)
		if err != nil {
			continue
		}
		vol := new(big.Rat).Mul(price, qty)
		sv, ok := perSymbol[tr.SymbolID]
		if !ok {
			sv = newSymbolVolume()
			perSymbol[tr.SymbolID] = sv
		}
		switch strings.ToLower(strings.TrimSpace(tr.Side)) {
		case "buy":
			sv.buy.Add(sv.buy, vol)
			sv.buyN++
			totalBuy.Add(totalBuy, vol)
		case "sell":
			sv.sell.Add(sv.sell, vol)
			sv.sellN++
			totalSell.Add(totalSell, vol)
		}
	}
	return perSymbol, totalBuy, totalSell, unique, dups
}

func main() {
	log.SetFlags(log.LstdFlags)
	dateFlag := flag.String("date", "", "tanggal WIB (YYYY-MM-DD), default: hari ini")
	limitFlag := flag.Int("limit", 100, "ukuran halaman Trades.List (maks kontrak server)")
	accountFlag := flag.String("account", "main", "akun (main)")
	flag.Parse()

	loc, err := time.LoadLocation("Asia/Jakarta")
	if err != nil {
		log.Fatal(err)
	}
	day := time.Now().In(loc)
	if *dateFlag != "" {
		d, err := time.ParseInLocation("2006-01-02", *dateFlag, loc)
		if err != nil {
			log.Fatalf("tanggal tidak valid (pakai YYYY-MM-DD): %v", err)
		}
		day = d
	}
	startWIB := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	endWIB := startWIB.Add(24 * time.Hour)
	startNs := uint64(startWIB.UnixNano())
	endNs := uint64(endWIB.UnixNano())
	fmt.Printf("tanggal (WIB): %s\nwindow UTC: %s s.d. %s\n",
		startWIB.Format("2006-01-02"),
		startWIB.UTC().Format("2006-01-02 15:04:05"),
		endWIB.UTC().Format("2006-01-02 15:04:05"))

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
		// Query fill sehari penuh berat bagi server saat API storm;
		// default SDK 10 detik terlalu pendek.
		Timeout: 60 * time.Second,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer client.Close()
	ctx := context.Background()
	if err := client.WaitForCatalogs(ctx); err != nil {
		log.Fatal(err)
	}

	// Ambil semua fill dalam window, halaman demi halaman.
	var all []models.UserTrade
	pageToken := ""
	for {
		var page models.UserTradesList
		listErr := func() error {
			kctx, cancel := context.WithTimeout(ctx, 55*time.Second)
			defer cancel()
			token := pageToken
			var pt *string
			if token != "" {
				pt = &token
			}
			opts := models.ListUserTradesOptions{StartTsNs: &startNs, EndTsNs: &endNs}
			res, lerr := client.Trades.List(kctx, *accountFlag, nil, nil, nil, *limitFlag, pt, nil, opts)
			if lerr != nil {
				return lerr
			}
			page = res
			return nil
		}
		var err error
		for attempt := 1; attempt <= 3; attempt++ {
			err = listErr()
			if err == nil {
				break
			}
			if !isRetryable(err) || attempt == 3 {
				log.Fatalf("Trades.List: %v", err)
			}
			log.Printf("Trades.List gagal (percobaan %d/3, retry): %v", attempt, err)
			time.Sleep(time.Duration(attempt*2) * time.Second)
		}
		all = append(all, page.Trades...)
		if page.NextPageToken == "" {
			break
		}
		pageToken = page.NextPageToken
	}
	fmt.Printf("trade mentah dari API: %d\n", len(all))

	// Filter client-side ke window (pengaman) + agregasi dedup.
	inWindow := make([]models.UserTrade, 0, len(all))
	for _, tr := range all {
		ts, perr := strconv.ParseInt(strings.TrimSpace(tr.TsNs), 10, 64)
		if perr != nil {
			continue
		}
		if uint64(ts) < startNs || uint64(ts) >= endNs {
			continue
		}
		inWindow = append(inWindow, tr)
	}
	perSymbol, totalBuy, totalSell, unique, dups := aggregate(inWindow)
	total := new(big.Rat).Add(totalBuy, totalSell)

	// Nama simbol.
	names := []uint32{}
	for id := range perSymbol {
		names = append(names, id)
	}
	sort.Slice(names, func(i, j int) bool { return names[i] < names[j] })
	fmt.Println("=== VOLUME PER SIMBOL (fill settled, dedup match_id) ===")
	for _, id := range names {
		sv := perSymbol[id]
		sym := fmt.Sprintf("symbol_id=%d", id)
		if s := client.Catalogs.SymbolForSymbolID(id); s != nil {
			sym = *s
		}
		fmt.Printf("%-12s beli $%s (%d) | jual $%s (%d)\n",
			sym, fmtUSD(sv.buy), sv.buyN, fmtUSD(sv.sell), sv.sellN)
	}
	fmt.Printf("volume beli : $%s\n", fmtUSD(totalBuy))
	fmt.Printf("volume jual : $%s\n", fmtUSD(totalSell))
	fmt.Printf("volume total: $%s\n", fmtUSD(total))
	// Persen VIP (penyebut sama seperti volume-track.sh).
	totF, _ := total.Float64()
	fmt.Printf("progres VIP 5 ($10M): %.3f%%\n", totF/10_000_000*100)
	fmt.Printf("progres VIP 10 ($500M): %.4f%%\n", totF/500_000_000*100)
	fmt.Printf("fill unik: %d (duplikat dibuang: %d, di luar window dibuang: %d)\n", unique, dups, len(all)-len(inWindow))
}
