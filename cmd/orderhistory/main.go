package main

// cmd/orderhistory: baca riwayat order (read-only) dari exchange.
// Penggunaan: go run ./cmd/orderhistory [jumlah]  (default 15)
// Menampilkan order terbaru dulu: simbol, side, status, harga, qty, terisi.

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	polyester "github.com/Fabric-Labs/polyester-sdk-go"
	"github.com/Fabric-Labs/polyester-sdk-go/auth"
)

var secretLine = regexp.MustCompile(`^\$env:([A-Za-z_][A-Za-z0-9_]*)\s*=\s*[\"'](.*)[\"']\s*$`)
var slotID = regexp.MustCompile(`^(slot-[a-z]+)-(\d+)-(\d+)$`)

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
	limit := 15
	if len(os.Args) > 1 {
		if n, err := strconv.Atoi(os.Args[1]); err == nil && n > 0 {
			limit = n
		}
	}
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
	res, err := client.Orders.ListHistory(ctx, nil, nil, nil, nil, nil, limit, false, false, nil)
	if err != nil {
		log.Fatalf("ListHistory: %v", err)
	}
	now := time.Now()
	for _, o := range res.Orders {
		sym := ""
		if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
			sym = *s
		} else {
			sym = fmt.Sprintf("symbol_id=%d", o.SymbolID)
		}
		qty, _ := o.OrigQty.Format()
		cum, _ := o.CumQty.Format()
		px := o.Price.Format()
		when := ""
		if m := slotID.FindStringSubmatch(o.ClientOrderID); m != nil {
			ns, _ := strconv.ParseInt(m[2], 10, 64)
			when = time.Unix(0, ns).UTC().Format("15:04:05")
		}
		fmt.Printf("%s %-12s %-4s %-9s harga=%-12s qty=%-14s terisi=%-14s oid=%s\n",
			when, sym, o.Side, o.Status, px, qty, cum, o.OrderID)
	}
	_ = now
}
