package main

// cmd/listtriggers: daftar trigger OCO/trigger TERBUKA (read-only) dengan
// paginasi penuh. ListOpen biasa TIDAK menampilkan OCO — trigger hidup di
// Triggers API. Dipakai untuk memeriksa apakah suatu posisi sudah dipegang
// OCO (mis. LTC pasca-restart) sebelum relist mencoba jual ulang.
// TIDAK mengirim/membatalkan apa pun.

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
	status := []string{"created", "armed", "running", "paused"}
	var pageToken *string
	total := 0
	for {
		res, err := client.Triggers.List(ctx, nil, nil, nil, status, 100, pageToken)
		if err != nil {
			log.Fatalf("ListTriggers: %v", err)
		}
		for _, t := range res.Triggers {
			total++
			qty, _ := t.Qty.Format()
			tp := t.TriggerPrice.Format()
			fmt.Printf("%-12s %-5s %-9s type=%-8s qty=%-16s trigPx=%-12s list=%s trig=%s\n",
				t.Symbol, t.Side, t.Status, t.TriggerType, qty, tp, t.OrderListID, t.TriggerID)
		}
		if res.NextPageToken == "" {
			break
		}
		pageToken = &res.NextPageToken
	}
	fmt.Printf("TOTAL trigger terbuka: %d\n", total)
}
