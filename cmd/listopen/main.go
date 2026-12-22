package main

// cmd/listopen: daftar SEMUA order terbuka (read-only) dengan paginasi penuh.
// Menampilkan client_order_id agar terlihat order bot (slot-*) vs lainnya,
// plus umur dari unixnano di client id. TIDAK mengirim/membatalkan apa pun.

import (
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
	"bufio"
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
	nowNs := time.Now().UnixNano()
	var pageToken *string
	limit := 100
	total := 0
	for {
		res, err := client.Orders.ListOpen(ctx, nil, nil, pageToken, &limit, false, false, nil)
		if err != nil {
			log.Fatalf("ListOpen: %v", err)
		}
		for _, o := range res.Orders {
			total++
			sym := ""
			if s := client.Catalogs.SymbolForSymbolID(o.SymbolID); s != nil {
				sym = *s
			} else {
				sym = fmt.Sprintf("symbol_id=%d", o.SymbolID)
			}
			qty, _ := o.LeavesQty.Format()
			px := o.Price.Format()
			age := "? "
			if m := slotID.FindStringSubmatch(o.ClientOrderID); m != nil {
				ns, _ := strconv.ParseInt(m[2], 10, 64)
				age = fmt.Sprintf("%5.1fm", float64(nowNs-ns)/1e9/60)
			}
			fmt.Printf("%-12s %-4s %-8s leaves=%-14s harga=%-12s umur=%s oid=%s client=%s\n",
				sym, o.Side, o.Status, qty, px, age, o.OrderID, o.ClientOrderID)
		}
		if res.NextPageToken == "" {
			break
		}
		pageToken = &res.NextPageToken
	}
	fmt.Printf("TOTAL order terbuka: %d\n", total)
}
